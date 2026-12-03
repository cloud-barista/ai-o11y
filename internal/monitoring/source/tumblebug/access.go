package tumblebug

import (
	"context"
	"fmt"

	"github.com/cloud-barista/ai-o11y/internal/deploy"
	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// defaultSSHPort is used when a node reports no SSH port.
const defaultSSHPort = 22

var _ deploy.AccessSource = (*Source)(nil)

// Access implements deploy.AccessSource: it reads the target's node and its
// SSH key (sshPort is a number in model.NodeInfo, CB-Tumblebug v0.13.5
// src/core/model/infra.go), as ai-app does (internal/tumblebug GetNodeAccess). The public IP is
// preferred and the private IP is the fallback, for a node reached from its
// own network; the user is the node's user name, then the one CB-Tumblebug
// verified on the key, then the key's.
func (s *Source) Access(ctx context.Context, t monitoring.Target) (deploy.Access, error) {
	nsID, infraID, nodeID := t.Extra[ExtraNamespace], t.Extra[ExtraInfra], t.Extra[ExtraNode]
	if nsID == "" || infraID == "" || nodeID == "" {
		return deploy.Access{}, fmt.Errorf("%w: target %s has no CB-Tumblebug %s, %s and %s", deploy.ErrNoAccess, t.EntityID, ExtraNamespace, ExtraInfra, ExtraNode)
	}
	n, err := s.client.getNode(ctx, nsID, infraID, nodeID)
	if err != nil {
		return deploy.Access{}, fmt.Errorf("failed to get node %s/%s/%s: %w", nsID, infraID, nodeID, err)
	}
	if n.SSHKeyID == "" {
		return deploy.Access{}, fmt.Errorf("%w: node %s/%s/%s has no SSH key", deploy.ErrNoAccess, nsID, infraID, nodeID)
	}
	key, err := s.client.getSSHKey(ctx, nsID, n.SSHKeyID)
	if err != nil {
		return deploy.Access{}, fmt.Errorf("failed to get SSH key %q: %w", n.SSHKeyID, err)
	}
	a := deploy.Access{
		Host: first(n.PublicIP, n.PrivateIP), Port: defaultSSHPort,
		User: first(n.NodeUserName, key.VerifiedUsername, key.Username), PrivateKey: key.PrivateKey,
	}
	if n.SSHPort > 0 {
		a.Port = n.SSHPort
	}
	switch {
	case a.Host == "":
		return deploy.Access{}, fmt.Errorf("%w: node %s/%s/%s has neither a public nor a private IP", deploy.ErrNoAccess, nsID, infraID, nodeID)
	case a.User == "":
		return deploy.Access{}, fmt.Errorf("%w: no user name on node %s/%s/%s or SSH key %q", deploy.ErrNoAccess, nsID, infraID, nodeID, n.SSHKeyID)
	case a.PrivateKey == "":
		return deploy.Access{}, fmt.Errorf("%w: SSH key %q holds no private key", deploy.ErrNoAccess, n.SSHKeyID)
	}
	return a, nil
}

func first(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
