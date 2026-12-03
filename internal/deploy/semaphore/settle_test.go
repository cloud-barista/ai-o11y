package semaphore

import (
	"context"
	"testing"
	"time"
)

// leftRun registers what a run registers and starts its task, the way a
// caller that crashed mid-run leaves them, and returns their Ref.
func leftRun(t *testing.T, c *Client) Ref {
	t.Helper()
	ctx := context.Background()
	spec := testSpec()
	projectID, templateID, err := c.setup(ctx, spec.Playbook, nil)
	if err != nil {
		t.Fatal(err)
	}
	keyID, err := c.CreateSSHKey(ctx, projectID, "aio11y-left", spec.User, spec.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	invID, err := c.CreateInventory(ctx, projectID, "aio11y-left", inventoryText(spec), keyID)
	if err != nil {
		t.Fatal(err)
	}
	task, err := c.StartTask(ctx, projectID, templateID, invID, nil)
	if err != nil {
		t.Fatal(err)
	}
	return Ref{ProjectID: projectID, KeyID: keyID, InventoryID: invID, TaskID: task.ID}
}

func TestSettleEndedTask(t *testing.T) {
	fake := newFakeSemaphore()
	c := newTestClient(t, fake, 5*time.Second)
	ref := leftRun(t, c)
	fake.statuses = []string{StatusSuccess}

	got, err := c.Settle(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusSuccess || got.Stopped || len(got.CleanupErrors) != 0 {
		t.Fatalf("settled = %+v", got)
	}
	if fake.stopped {
		t.Error("an ended task was asked to stop")
	}
	assertCleanedUp(t, fake)
}

func TestSettleRunningTask(t *testing.T) {
	fake := newFakeSemaphore()
	c := newTestClient(t, fake, 5*time.Second)
	ref := leftRun(t, c)
	fake.statuses = []string{StatusRunning}

	got, err := c.Settle(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Stopped || got.Status != StatusStopped {
		t.Fatalf("settled = %+v, want the task stopped", got)
	}
	assertCleanedUp(t, fake)
}

func TestSettleUnreadableTaskKeepsResources(t *testing.T) {
	fake := newFakeSemaphore()
	c := newTestClient(t, fake, 5*time.Second)
	ref := leftRun(t, c)
	ref.TaskID = 999 // the fake answers 400 for an unknown task

	if _, err := c.Settle(context.Background(), ref); err == nil {
		t.Fatal("Settle succeeded without reading the task")
	}
	if fake.count("keys") != 1 || fake.count("inventory") != 1 {
		t.Error("the key or the inventory was deleted although the task could not be read")
	}
}

func TestSettleAgainAfterCleanup(t *testing.T) {
	fake := newFakeSemaphore()
	c := newTestClient(t, fake, 5*time.Second)
	ref := leftRun(t, c)
	fake.statuses = []string{StatusError}
	if _, err := c.Settle(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	got, err := c.Settle(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusError || len(got.CleanupErrors) != 0 {
		t.Fatalf("second settle = %+v, want the resources already gone counted as deleted", got)
	}
}

func TestSettleNothingRegistered(t *testing.T) {
	c := newTestClient(t, newFakeSemaphore(), 5*time.Second)
	got, err := c.Settle(context.Background(), Ref{})
	if err != nil || got.Status != "" {
		t.Fatalf("settled = %+v, %v", got, err)
	}
}

func TestRunTracksWhatItRegisters(t *testing.T) {
	fake := newFakeSemaphore()
	c := newTestClient(t, fake, 5*time.Second)
	spec := testSpec()
	var refs []Ref
	spec.Track = func(r Ref) { refs = append(refs, r) }
	res, err := c.Run(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 3 {
		t.Fatalf("tracked %d times, want after the key, the inventory and the task", len(refs))
	}
	last := refs[2]
	if last.ProjectID == 0 || last.KeyID == 0 || last.InventoryID == 0 || last.TaskID != res.TaskID {
		t.Errorf("last ref = %+v, task %d", last, res.TaskID)
	}
	if refs[0].InventoryID != 0 || refs[0].TaskID != 0 || refs[1].TaskID != 0 {
		t.Errorf("refs = %+v, want each to hold only what was registered by then", refs)
	}
}
