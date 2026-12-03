package rest

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"

	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"

	"github.com/cloud-barista/ai-o11y/internal/deploy"
	"github.com/cloud-barista/ai-o11y/internal/model"
	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/mapping"
)

var msgNoDeploy = model.SimpleMsg{Message: "Deployment is not configured: it needs Semaphore, the database and CB-Tumblebug"}

func jobInfo(j deploy.Job) model.JobInfo {
	out := j.Output
	if out == nil {
		out = []string{}
	}
	return model.JobInfo{
		ID: j.ID, TargetID: j.TargetID, Action: j.Action, Status: j.Status, TaskID: j.TaskID,
		Error: j.Error, Output: out, StartedAt: j.StartedAt, FinishedAt: j.FinishedAt,
	}
}

// startJob starts action on the target of the path and answers the job.
func (h *handler) startJob(c echo.Context, action string) error {
	if h.Deploy == nil {
		return c.JSON(http.StatusServiceUnavailable, msgNoDeploy)
	}
	id := c.Param("targetId")
	j, err := h.Deploy.Start(c.Request().Context(), id, action)
	switch {
	case errors.Is(err, monitoring.ErrTargetNotFound):
		return c.JSON(http.StatusNotFound, model.SimpleMsg{Message: "Target is not registered"})
	case errors.Is(err, deploy.ErrBusy):
		return c.JSON(http.StatusConflict, model.SimpleMsg{Message: "A job is already running on the target"})
	case err != nil:
		log.Error().Err(err).Str("targetId", id).Str("action", action).Msg("Failed to start the deploy job")
		return c.JSON(http.StatusInternalServerError, model.SimpleMsg{Message: "Deploy job could not start"})
	}
	return c.JSON(http.StatusAccepted, jobInfo(j))
}

// RestPostTargetAgent godoc
// @ID PostTargetAgent
// @Summary Install the collector on a target's VM
// @Description Install (or reinstall) the collector on the target's VM through Semaphore, in the background: the VM is reached with the SSH key CB-Tumblebug holds for it, which is registered in Semaphore for this run only. The VM registers itself, fetches its configuration and downloads the collector from ai-o11y (AIO11Y_PUBLIC_URL), with a token that opens only those routes and ends with the run. Poll the job for the outcome.
// @Tags [Deploy] Collector
// @Produce json
// @Param targetId path string true "Target id (CB-Tumblebug node Uid)"
// @Success 202 {object} model.JobInfo
// @Failure 404 {object} model.SimpleMsg
// @Failure 409 {object} model.SimpleMsg "A job is already running on the target"
// @Failure 500 {object} model.SimpleMsg
// @Failure 503 {object} model.SimpleMsg
// @Security BearerAuth
// @Failure 401 {object} model.SimpleMsg "Missing or wrong bearer token"
// @Router /targets/{targetId}/agent [post]
func (h *handler) RestPostTargetAgent(c echo.Context) error {
	return h.startJob(c, deploy.ActionInstall)
}

// RestPostTargetAgentConfig godoc
// @ID PostTargetAgentConfig
// @Summary Apply a target's collector configuration
// @Description Have the collector on the target's VM fetch its configuration again and reload it in place (SIGHUP), without a restart, in the background. The new configuration is validated on the VM first; one that does not validate leaves the running one. Poll the job for the outcome.
// @Tags [Deploy] Collector
// @Produce json
// @Param targetId path string true "Target id (CB-Tumblebug node Uid)"
// @Success 202 {object} model.JobInfo
// @Failure 404 {object} model.SimpleMsg
// @Failure 409 {object} model.SimpleMsg "A job is already running on the target"
// @Failure 500 {object} model.SimpleMsg
// @Failure 503 {object} model.SimpleMsg
// @Security BearerAuth
// @Failure 401 {object} model.SimpleMsg "Missing or wrong bearer token"
// @Router /targets/{targetId}/agent/config [post]
func (h *handler) RestPostTargetAgentConfig(c echo.Context) error {
	return h.startJob(c, deploy.ActionConfig)
}

// RestDeleteTargetAgent godoc
// @ID DeleteTargetAgent
// @Summary Remove the collector from a target's VM
// @Description Stop and remove the collector, its configuration and disk queue from the target's VM, in the background. The target stays registered and its stored series stay in the backend. Poll the job for the outcome.
// @Tags [Deploy] Collector
// @Produce json
// @Param targetId path string true "Target id (CB-Tumblebug node Uid)"
// @Success 202 {object} model.JobInfo
// @Failure 404 {object} model.SimpleMsg
// @Failure 409 {object} model.SimpleMsg "A job is already running on the target"
// @Failure 500 {object} model.SimpleMsg
// @Failure 503 {object} model.SimpleMsg
// @Security BearerAuth
// @Failure 401 {object} model.SimpleMsg "Missing or wrong bearer token"
// @Router /targets/{targetId}/agent [delete]
func (h *handler) RestDeleteTargetAgent(c echo.Context) error {
	return h.startJob(c, deploy.ActionUninstall)
}

// RestGetJob godoc
// @ID GetJob
// @Summary Get a deploy job
// @Description Get a collector install, configuration or removal job: its status, Semaphore task and the end of the playbook's log.
// @Tags [Deploy] Collector
// @Produce json
// @Param jobId path string true "Job id"
// @Success 200 {object} model.JobInfo
// @Failure 404 {object} model.SimpleMsg
// @Failure 500 {object} model.SimpleMsg
// @Failure 503 {object} model.SimpleMsg
// @Security BearerAuth
// @Failure 401 {object} model.SimpleMsg "Missing or wrong bearer token"
// @Router /jobs/{jobId} [get]
func (h *handler) RestGetJob(c echo.Context) error {
	if h.Deploy == nil {
		return c.JSON(http.StatusServiceUnavailable, msgNoDeploy)
	}
	j, err := h.Deploy.Jobs.Get(c.Request().Context(), c.Param("jobId"))
	switch {
	case errors.Is(err, deploy.ErrJobNotFound):
		return c.JSON(http.StatusNotFound, model.SimpleMsg{Message: "Job not found"})
	case err != nil:
		log.Error().Err(err).Msg("Failed to read the job")
		return c.JSON(http.StatusInternalServerError, model.SimpleMsg{Message: "Job read failed"})
	}
	return c.JSON(http.StatusOK, jobInfo(j))
}

// RestGetTargetJobs godoc
// @ID GetTargetJobs
// @Summary List a target's deploy jobs
// @Description List the collector jobs of a target, newest first (up to 50).
// @Tags [Deploy] Collector
// @Produce json
// @Param targetId path string true "Target id (CB-Tumblebug node Uid)"
// @Success 200 {object} model.JobListResp
// @Failure 500 {object} model.SimpleMsg
// @Failure 503 {object} model.SimpleMsg
// @Security BearerAuth
// @Failure 401 {object} model.SimpleMsg "Missing or wrong bearer token"
// @Router /targets/{targetId}/jobs [get]
func (h *handler) RestGetTargetJobs(c echo.Context) error {
	if h.Deploy == nil {
		return c.JSON(http.StatusServiceUnavailable, msgNoDeploy)
	}
	jobs, err := h.Deploy.Jobs.List(c.Request().Context(), c.Param("targetId"), 50)
	if err != nil {
		log.Error().Err(err).Msg("Failed to list jobs")
		return c.JSON(http.StatusInternalServerError, model.SimpleMsg{Message: "Job read failed"})
	}
	resp := model.JobListResp{Jobs: []model.JobInfo{}}
	for _, j := range jobs {
		resp.Jobs = append(resp.Jobs, jobInfo(j))
	}
	return c.JSON(http.StatusOK, resp)
}

// RestPatchTargetLabels godoc
// @ID PatchTargetLabels
// @Summary Set a target's labels
// @Description Set and remove a target's labels. A label is the attribute label.<name>: queries select by it at once (select.label.<name>=<value>), with no change on the VM, and it stays when the platform describes the target again.
// @Tags [Monitoring] Targets
// @Accept json
// @Produce json
// @Param targetId path string true "Target id (CB-Tumblebug node Uid)"
// @Param labels body model.LabelsReq true "Labels to set and remove"
// @Success 200 {object} model.TargetInfo
// @Failure 400 {object} model.SimpleMsg
// @Failure 404 {object} model.SimpleMsg
// @Failure 500 {object} model.SimpleMsg
// @Failure 503 {object} model.SimpleMsg
// @Security BearerAuth
// @Failure 401 {object} model.SimpleMsg "Missing or wrong bearer token"
// @Router /targets/{targetId}/labels [patch]
func (h *handler) RestPatchTargetLabels(c echo.Context) error {
	if h.Targets == nil {
		return c.JSON(http.StatusServiceUnavailable, msgNoStore)
	}
	var req model.LabelsReq
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, model.SimpleMsg{Message: "Malformed request body: check JSON syntax"})
	}
	if len(req.Set) == 0 && len(req.Remove) == 0 {
		return c.JSON(http.StatusBadRequest, model.SimpleMsg{Message: "set or remove is required"})
	}
	ctx := c.Request().Context()
	id := c.Param("targetId")
	err := h.Targets.SetLabels(ctx, id, req.Set, req.Remove)
	switch {
	case errors.Is(err, monitoring.ErrTargetNotFound):
		return c.JSON(http.StatusNotFound, model.SimpleMsg{Message: "Target is not registered"})
	case errors.Is(err, mapping.ErrInvalidTarget):
		return c.JSON(http.StatusBadRequest, model.SimpleMsg{Message: "A label needs a name and a value of up to 255 characters, the name up to 58"})
	case err != nil:
		log.Error().Err(err).Str("targetId", id).Msg("Failed to set labels")
		return c.JSON(http.StatusInternalServerError, model.SimpleMsg{Message: "Label update failed"})
	}
	t, ok, err := h.lookup(c)
	if !ok {
		return err
	}
	return c.JSON(http.StatusOK, targetInfo(t))
}

// RestGetAgentSecrets godoc
// @ID GetAgentSecrets
// @Summary Get what collectors write with
// @Description The backend write password or token (AIO11Y_BACKEND_WRITE_PASSWORD, AIO11Y_BACKEND_WRITE_TOKEN), for an install run to give the collector. Answered to ai-o11y's token or a run token.
// @Tags [Deploy] Collector
// @Produce json
// @Success 200 {object} model.AgentSecretsResp
// @Security BearerAuth
// @Failure 401 {object} model.SimpleMsg "Missing or wrong bearer token"
// @Router /agent/secrets [get]
func (h *handler) RestGetAgentSecrets(c echo.Context) error {
	return c.JSON(http.StatusOK, model.AgentSecretsResp{WritePassword: h.AgentSecrets.WritePassword, WriteToken: h.AgentSecrets.WriteToken})
}

// archPattern is a binary's platform, such as linux-amd64.
var archPattern = regexp.MustCompile(`^linux-(amd64|arm64)$`)

// RestGetAgentBinary godoc
// @ID GetAgentBinary
// @Summary Download the collector
// @Description Download the collector binary built into this server for a platform (linux-amd64, linux-arm64). Open: the binary holds no secret, and install.sh downloads it without a token.
// @Tags [Deploy] Collector
// @Produce octet-stream
// @Param platform path string true "Platform" Enums(linux-amd64, linux-arm64)
// @Success 200 {file} binary
// @Failure 400 {object} model.SimpleMsg
// @Failure 404 {object} model.SimpleMsg
// @Router /agent/binary/{platform} [get]
func (h *handler) RestGetAgentBinary(c echo.Context) error {
	p := c.Param("platform")
	if !archPattern.MatchString(p) {
		return c.JSON(http.StatusBadRequest, model.SimpleMsg{Message: "platform must be linux-amd64 or linux-arm64"})
	}
	if h.CollectorBinaryDir == "" {
		return c.JSON(http.StatusNotFound, model.SimpleMsg{Message: "No collector binary in this server"})
	}
	path := filepath.Join(h.CollectorBinaryDir, p, "aio11y-otelcol")
	if _, err := os.Stat(path); err != nil {
		return c.JSON(http.StatusNotFound, model.SimpleMsg{Message: "No collector binary for " + p})
	}
	return c.Attachment(path, "aio11y-otelcol")
}
