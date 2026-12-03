package semaphore

import (
	"context"
	"fmt"
	"net/http"
)

// Settled is what Settle found and did.
type Settled struct {
	// Status is the task's final status, or the last one seen when it did
	// not stop in time. Empty when no task was registered.
	Status string
	// Stopped is true when the task was still running and Settle stopped
	// it: its outcome is then not the playbook's.
	Stopped bool
	// CleanupErrors lists the registered resources that could not be
	// deleted. A key named here may still be stored in Semaphore.
	CleanupErrors []string
}

// Settle ends a run that nobody follows any more, such as one whose caller
// crashed: it reads the task, stops it when it still runs, and deletes the
// run's inventory and key. A resource already gone counts as deleted, so
// Settle can be called again.
//
// It returns an error, deleting nothing, when the task cannot be read or did
// not stop: the caller then tries again later, rather than deleting a key a
// running task still uses.
func (c *Client) Settle(ctx context.Context, ref Ref) (*Settled, error) {
	out := &Settled{}
	if ref.ProjectID == 0 {
		return out, nil
	}
	if ref.TaskID != 0 {
		task, err := c.GetTask(ctx, ref.ProjectID, ref.TaskID)
		if err != nil {
			return nil, err
		}
		result := &RunResult{TaskID: ref.TaskID, Status: task.Status}
		if !IsFinished(task.Status) {
			c.stop(ctx, ref.ProjectID, result)
			out.Stopped = true
		}
		out.Status = result.Status
		if !IsFinished(result.Status) {
			return nil, fmt.Errorf("semaphore task %d did not stop (status %q)", ref.TaskID, result.Status)
		}
	}
	// Inventory first: Semaphore refuses to delete a key an inventory uses.
	if ref.InventoryID != 0 {
		if err := c.DeleteInventory(ctx, ref.ProjectID, ref.InventoryID); err != nil && StatusCode(err) != http.StatusNotFound {
			out.CleanupErrors = append(out.CleanupErrors, fmt.Sprintf("inventory %d: %v", ref.InventoryID, err))
		}
	}
	if ref.KeyID != 0 {
		if err := c.DeleteKey(ctx, ref.ProjectID, ref.KeyID); err != nil && StatusCode(err) != http.StatusNotFound {
			out.CleanupErrors = append(out.CleanupErrors, fmt.Sprintf("key %d: %v", ref.KeyID, err))
		}
	}
	return out, nil
}
