package deploy

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"sync"
	"time"
)

// Tokens are the one-run tokens a playbook's VM calls ai-o11y with. A run's
// extra variables are kept with its task in Semaphore, so ai-o11y's own
// token is not passed there: each run gets a token of its own that opens only
// the routes an install reads (Scope), is revoked when the run ends and
// expires on its own after TTL. Only their hashes are held.
type Tokens struct {
	TTL time.Duration
	Now func() time.Time

	mu     sync.Mutex
	tokens map[[sha256.Size]byte]grant
}

type grant struct {
	target  string
	expires time.Time
}

// DefaultTokenTTL bounds a run token's life past a run that never ends.
const DefaultTokenTTL = 45 * time.Minute

func (t *Tokens) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

// Issue returns a new token for a run on target.
func (t *Tokens) Issue(target string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)
	ttl := t.TTL
	if ttl <= 0 {
		ttl = DefaultTokenTTL
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tokens == nil {
		t.tokens = map[[sha256.Size]byte]grant{}
	}
	now := t.now()
	for h, g := range t.tokens {
		if now.After(g.expires) {
			delete(t.tokens, h)
		}
	}
	t.tokens[sha256.Sum256([]byte(token))] = grant{target: target, expires: now.Add(ttl)}
	return token, nil
}

// Revoke ends a token.
func (t *Tokens) Revoke(token string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.tokens, sha256.Sum256([]byte(token)))
}

// Valid reports whether token is a live run token, and the target it was
// issued for.
func (t *Tokens) Valid(token []byte) (string, bool) {
	if len(token) == 0 {
		return "", false
	}
	sum := sha256.Sum256(token)
	t.mu.Lock()
	defer t.mu.Unlock()
	for h, g := range t.tokens {
		if subtle.ConstantTimeCompare(h[:], sum[:]) == 1 {
			return g.target, !t.now().After(g.expires)
		}
	}
	return "", false
}
