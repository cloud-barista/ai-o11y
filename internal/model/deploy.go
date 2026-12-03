package model

import "time"

// JobInfo is one run of a collector playbook against a target's VM.
type JobInfo struct {
	ID       string `json:"id" example:"5f0c2a1e-8b9d-4c3e-9f1a-2b3c4d5e6f70"`
	TargetID string `json:"targetId" example:"d44ikdomt0tac4ejrmmg"`
	// Action is install, config (fetch the configuration again and reload)
	// or uninstall.
	Action string `json:"action" example:"install" enums:"install,config,uninstall"`
	// Status interrupted: ai-o11y stopped while the job ran and, on its next
	// start, Semaphore could not tell how the job ended (its task was still
	// running and was stopped, or Semaphore did not answer). What the VM
	// ended up with is unknown; run the job again.
	Status string `json:"status" example:"running" enums:"running,success,failed,interrupted"`
	// TaskID is the Semaphore task, 0 when none started.
	TaskID int `json:"taskId" example:"12"`
	// Error says why a failed job failed.
	Error string `json:"error,omitempty"`
	// Output is the end of the playbook's log.
	Output     []string   `json:"output"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// JobListResp is a target's jobs, newest first.
type JobListResp struct {
	Jobs []JobInfo `json:"jobs"`
}

// LabelsReq sets and removes a target's labels. A label is stored as the
// attribute label.<name>, selectable as select.label.<name>, and kept when
// the platform describes the target again (a sync, a reinstall).
type LabelsReq struct {
	Set    map[string]string `json:"set,omitempty"`
	Remove []string          `json:"remove,omitempty"`
}

// AgentSecretsResp is what a collector writes to the backend with, handed
// to an install run.
type AgentSecretsResp struct {
	WritePassword string `json:"writePassword,omitempty"`
	WriteToken    string `json:"writeToken,omitempty"`
}
