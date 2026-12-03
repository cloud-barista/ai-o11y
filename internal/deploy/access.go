// Package deploy installs, reconfigures and removes the collector on a VM:
// it reads how to reach the VM (AccessSource), registers a one-run key and
// inventory in Semaphore, runs the collector playbook there and keeps the
// run as a job. The flow is ai-app's (internal/semaphore): nothing about a
// VM's key is kept by ai-o11y, and the key Semaphore holds for the run is
// deleted after it.
package deploy

import (
	"context"
	"errors"
	"fmt"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// Access is how to reach a VM over SSH.
//
// PrivateKey is never encoded to JSON and never printed by the fmt verbs.
type Access struct {
	Host       string `json:"host"`
	Port       int    `json:"port"`
	User       string `json:"user"`
	PrivateKey string `json:"-"`
}

// String keeps the private key out of %v and %+v.
func (a Access) String() string {
	key := ""
	if a.PrivateKey != "" {
		key = "<redacted>"
	}
	return fmt.Sprintf("Access{Host:%s Port:%d User:%s PrivateKey:%s}", a.Host, a.Port, a.User, key)
}

// GoString keeps the private key out of %#v.
func (a Access) GoString() string { return a.String() }

// AccessSource reads how to reach a target's VM. The key is read for one run
// and not kept: where keys live (CB-Tumblebug today) stays behind this.
type AccessSource interface {
	Access(ctx context.Context, t monitoring.Target) (Access, error)
}

// ErrNoAccess is returned when a target's VM cannot be reached from what its
// source knows, such as a target the source does not manage.
var ErrNoAccess = errors.New("no SSH access known for the target")
