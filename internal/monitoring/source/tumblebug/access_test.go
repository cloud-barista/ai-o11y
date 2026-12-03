package tumblebug

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloud-barista/ai-o11y/internal/deploy"
	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

func TestAccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tumblebug/ns/ns01/infra/infra01/node/node01":
			_, _ = w.Write([]byte(`{"id":"node01","uid":"u1","publicIP":"","privateIP":"10.0.0.5","sshPort":2222,"nodeUserName":"","sshKeyId":"key01"}`))
		case "/tumblebug/ns/ns01/resources/sshKey/key01":
			_, _ = w.Write([]byte(`{"id":"key01","username":"ubuntu","verifiedUsername":"cb-user","privateKey":"-----BEGIN KEY-----\nabc\n-----END KEY-----"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := newTestSource(srv.URL)
	tgt := monitoring.Target{EntityID: "u1", Extra: map[string]string{ExtraNamespace: "ns01", ExtraInfra: "infra01", ExtraNode: "node01"}}
	a, err := s.Access(context.Background(), tgt)
	if err != nil {
		t.Fatal(err)
	}
	if a.Host != "10.0.0.5" || a.Port != 2222 || a.User != "cb-user" || !strings.Contains(a.PrivateKey, "abc") {
		t.Errorf("access = %+v", a)
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v", a, a, a), "abc") {
		t.Error("the private key prints")
	}
	if _, err := s.Access(context.Background(), monitoring.Target{EntityID: "x"}); !errors.Is(err, deploy.ErrNoAccess) {
		t.Errorf("target without node names = %v, want ErrNoAccess", err)
	}
}
