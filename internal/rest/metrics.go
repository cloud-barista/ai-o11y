package rest

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"

	"github.com/cloud-barista/ai-o11y/internal/model"
	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/promapi"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/promql"
)

// RestGetAllMetrics godoc
// @ID GetAllMetrics
// @Summary List metrics
// @Description List the metric catalog: every field the API answers, with its unit, what one value belongs to (a VM or a sub-target such as a disk), where it comes from, and whether the configured storage answers it. Also lists the views a field can be asked for.
// @Tags [Monitoring] Metrics
// @Produce json
// @Success 200 {object} model.MetricListResp
// @Security BearerAuth
// @Failure 401 {object} model.SimpleMsg "Missing or wrong bearer token"
// @Router /metrics [get]
func (h *handler) RestGetAllMetrics(c echo.Context) error {
	fields := h.Catalog.Fields()
	resp := model.MetricListResp{Metrics: make([]model.MetricInfo, 0, len(fields)), Views: viewInfos()}
	for _, f := range fields {
		ok, reason := true, ""
		if h.Backend != nil {
			ok, reason = h.Backend.Support(f.Name)
		}
		resp.Metrics = append(resp.Metrics, model.MetricInfo{
			Name: f.Name, Area: f.Area, Unit: f.Unit, Kind: string(f.Kind), Target: f.TargetKind(),
			ZeroFill: f.ZeroFill, Requires: f.Requires, Description: f.Description, Source: f.Source,
			Supported: ok, Reason: reason,
		})
	}
	return c.JSON(http.StatusOK, resp)
}

// RestGetTargetMetrics godoc
// @ID GetTargetMetrics
// @Summary List a target's metrics
// @Description List the metric catalog as it stands for one target: which fields it has, from the collectors that run on it, and which it does not, with the reason.
// @Tags [Monitoring] Metrics
// @Produce json
// @Param targetId path string true "Target id (CB-Tumblebug node Uid)"
// @Success 200 {object} model.TargetMetricListResp
// @Failure 404 {object} model.SimpleMsg
// @Failure 500 {object} model.SimpleMsg
// @Failure 503 {object} model.SimpleMsg
// @Security BearerAuth
// @Failure 401 {object} model.SimpleMsg "Missing or wrong bearer token"
// @Router /targets/{targetId}/metrics [get]
func (h *handler) RestGetTargetMetrics(c echo.Context) error {
	if h.Backend == nil {
		return c.JSON(http.StatusServiceUnavailable, msgNoBackend)
	}
	t, ok, err := h.lookup(c)
	if !ok {
		return err
	}
	running := map[string]bool{}
	for _, k := range h.Collectors {
		if k.AppliesTo(t) {
			running[k.Name()] = true
		}
	}
	fields := h.Catalog.Fields()
	gpuRead := false
	for _, f := range fields {
		if f.Area == "gpu" && h.providedOn(f, running) {
			gpuRead = true
			break
		}
	}
	resp := model.TargetMetricListResp{TargetID: t.EntityID, Metrics: make([]model.TargetMetricInfo, 0, len(fields))}
	for _, f := range fields {
		reason := h.unsupported(f, t, running, gpuRead)
		resp.Metrics = append(resp.Metrics, model.TargetMetricInfo{
			Name: f.Name, Area: f.Area, Unit: f.Unit, Target: f.TargetKind(),
			Supported: reason == "", Reason: reason,
		})
	}
	return c.JSON(http.StatusOK, resp)
}

// unsupported says why target t does not have field f, or "" when it does:
// the storage cannot answer it, none of the collectors running on t provide
// it, or t lacks what it requires. gpuRead says a collector reads some GPU
// field on t. A GPU is known by its count or by its model alone, as the
// collectors decide (CB-Tumblebug leaves the count of some specs out).
func (h *handler) unsupported(f monitoring.Field, t monitoring.Target, running map[string]bool, gpuRead bool) string {
	if ok, reason := h.Backend.Support(f.Name); !ok {
		return reason
	}
	if !h.providedOn(f, running) {
		hasGPU := t.GPUCount > 0 || t.GPUModel != ""
		switch {
		case f.Area == "gpu" && hasGPU && !gpuRead:
			return "The target's GPU model names neither NVIDIA nor AMD, the only GPU vendors read yet"
		case f.Area == "gpu" && hasGPU:
			return "The collector for the target's GPU does not provide it"
		}
		return "No collector running on this target provides it"
	}
	for _, req := range f.Requires {
		os, isOS := strings.CutPrefix(req, "os:")
		switch {
		case isOS && t.OS == "":
			return "Needs " + os + "; the target's OS is unknown"
		case isOS && t.OS != os:
			return "Needs " + os
		case !isOS:
			return "Needs " + req + ", which is not known for the target"
		}
	}
	return ""
}

// providedOn reports whether one of the running collectors provides field f.
func (h *handler) providedOn(f monitoring.Field, running map[string]bool) bool {
	for _, collector := range h.Backend.Providers(f.Name) {
		if running[collector] {
			return true
		}
	}
	return false
}

// RestGetTargetSubTargets godoc
// @ID GetTargetSubTargets
// @Summary List a target's sub-targets
// @Description List the sub-targets of one kind the storage holds for a target, such as its disks, so a view can be asked for one of them (GET /metrics/{field}?disk=sda).
// @Tags [Monitoring] Metrics
// @Produce json
// @Param targetId path string true "Target id (CB-Tumblebug node Uid)"
// @Param kind query string true "Sub-target kind" Enums(disk, mount, interface, gpu, mig, process)
// @Success 200 {object} model.SubTargetListResp
// @Failure 400 {object} model.SimpleMsg
// @Failure 404 {object} model.SimpleMsg
// @Failure 502 {object} model.SimpleMsg "The metrics backend did not answer"
// @Failure 503 {object} model.SimpleMsg
// @Security BearerAuth
// @Failure 401 {object} model.SimpleMsg "Missing or wrong bearer token"
// @Router /targets/{targetId}/subtargets [get]
func (h *handler) RestGetTargetSubTargets(c echo.Context) error {
	if h.Backend == nil {
		return c.JSON(http.StatusServiceUnavailable, msgNoBackend)
	}
	t, ok, err := h.lookup(c)
	if !ok {
		return err
	}
	kind := c.QueryParam("kind")
	if kind == "" || kind == monitoring.TargetVM {
		return c.JSON(http.StatusBadRequest, model.SimpleMsg{Message: "kind is required: disk, mount, interface, gpu, mig or process"})
	}
	values, err := h.Backend.SubTargets(c.Request().Context(), t, kind)
	switch {
	case errors.Is(err, promql.ErrInvalidQuery):
		return c.JSON(http.StatusBadRequest, model.SimpleMsg{Message: "Unknown sub-target kind: " + kind})
	case err != nil:
		log.Error().Err(err).Str("targetId", t.EntityID).Str("kind", kind).Msg("Failed to list sub-targets")
		return c.JSON(http.StatusBadGateway, model.SimpleMsg{Message: "Metrics backend query failed"})
	}
	if values == nil {
		values = []string{}
	}
	return c.JSON(http.StatusOK, model.SubTargetListResp{TargetID: t.EntityID, Kind: kind, Values: values})
}

// RestGetMetric godoc
// @ID GetMetric
// @Summary Query a metric
// @Description Answer one field for a set of targets in one of the fixed views (GET /metrics lists them). Targets are targetId (repeatable) or, without one, every target whose attributes match the select.<attribute> parameters, such as select.provider=aws. With from, to and step the answer is a graph (shape range); without, one value per series (shape instant, or top for the top and bottom views). A sub-target is picked by a parameter named after its kind, such as disk=sda. A field the storage cannot answer gives 422 with supported false and the reason.
// @Tags [Monitoring] Metrics
// @Produce json
// @Param field path string true "Field name (see GET /metrics)" example(memory.used)
// @Param view query string false "View" Enums(default, top, bottom, vm-sum, vm-max, fleet-avg, fleet-sum, fleet-max, fleet-min)
// @Param targetId query []string false "Target ids" collectionFormat(multi)
// @Param from query string false "Graph start (RFC 3339)"
// @Param to query string false "Graph end (RFC 3339); alone, the time of the value"
// @Param step query string false "Graph step, such as 1m"
// @Param n query int false "How many series the top and bottom views keep (default 5)"
// @Success 200 {object} monitoring.Result
// @Failure 400 {object} model.SimpleMsg
// @Failure 404 {object} model.SimpleMsg "Unknown field or target"
// @Failure 422 {object} monitoring.Result "The storage cannot answer the field"
// @Failure 500 {object} model.SimpleMsg
// @Failure 502 {object} model.SimpleMsg "The metrics backend did not answer"
// @Failure 503 {object} model.SimpleMsg
// @Security BearerAuth
// @Failure 401 {object} model.SimpleMsg "Missing or wrong bearer token"
// @Router /metrics/{field} [get]
func (h *handler) RestGetMetric(c echo.Context) error {
	ctx := c.Request().Context()
	if h.Backend == nil {
		return c.JSON(http.StatusServiceUnavailable, msgNoBackend)
	}
	if h.Targets == nil {
		return c.JSON(http.StatusServiceUnavailable, msgNoStore)
	}
	f, err := h.Catalog.Lookup(c.Param("field"))
	if err != nil {
		return c.JSON(http.StatusNotFound, model.SimpleMsg{Message: "Unknown metric: see GET /metrics"})
	}
	if ok, reason := h.Backend.Support(f.Name); !ok {
		return c.JSON(http.StatusUnprocessableEntity, monitoring.Result{Field: f.Name, Unit: f.Unit, Supported: false, Reason: reason})
	}
	q, msg := requestOf(f, c)
	if msg != "" {
		return c.JSON(http.StatusBadRequest, model.SimpleMsg{Message: msg})
	}

	ids := c.QueryParams()["targetId"]
	switch {
	case len(ids) > 0:
		for _, id := range ids {
			t, err := h.Targets.Lookup(ctx, id)
			if errors.Is(err, monitoring.ErrTargetNotFound) {
				return c.JSON(http.StatusNotFound, model.SimpleMsg{Message: "Target is not registered: " + id})
			}
			if err != nil {
				log.Error().Err(err).Str("targetId", id).Msg("Failed to read target")
				return c.JSON(http.StatusInternalServerError, model.SimpleMsg{Message: "Target lookup failed"})
			}
			q.Targets = append(q.Targets, t)
		}
	default:
		sel := monitoring.Selector{}
		for k, v := range c.QueryParams() {
			if attr, ok := strings.CutPrefix(k, "select."); ok && len(v) > 0 {
				sel[attr] = v[0]
			}
		}
		if len(sel) == 0 {
			return c.JSON(http.StatusBadRequest, model.SimpleMsg{Message: "targetId or select.<attribute> is required"})
		}
		if q.Targets, err = h.Targets.Select(ctx, sel); err != nil {
			log.Error().Err(err).Msg("Failed to select targets")
			return c.JSON(http.StatusInternalServerError, model.SimpleMsg{Message: "Target selection failed"})
		}
	}
	if len(q.Targets) == 0 {
		return c.JSON(http.StatusOK, monitoring.Result{Field: f.Name, Unit: f.Unit, Supported: true, Series: []monitoring.ResultSeries{}})
	}

	res, err := h.Backend.Query(ctx, q)
	if err != nil {
		var apiErr *promapi.APIError
		switch {
		case errors.Is(err, promql.ErrInvalidQuery):
			log.Warn().Err(err).Str("metric", f.Name).Msg("Query could not be built")
			return c.JSON(http.StatusBadRequest, model.SimpleMsg{Message: "The view does not fit the metric"})
		case errors.As(err, &apiErr) && apiErr.Type == "bad_data":
			log.Warn().Err(err).Str("metric", f.Name).Msg("Metrics backend refused the query")
			return c.JSON(http.StatusBadRequest, model.SimpleMsg{Message: "Metrics backend refused the query: narrow the range or widen the step"})
		default:
			log.Error().Err(err).Str("metric", f.Name).Msg("Metrics backend query failed")
			return c.JSON(http.StatusBadGateway, model.SimpleMsg{Message: "Metrics backend query failed"})
		}
	}
	return c.JSON(http.StatusOK, res)
}

// requestOf builds the QueryRequest for field f from the view and time
// parameters of c, without its targets, or says what is wrong with them. A
// field whose collector leaves zeros out is always filled with 0.
func requestOf(f monitoring.Field, c echo.Context) (monitoring.QueryRequest, string) {
	q := monitoring.QueryRequest{Field: f.Name, FillZero: f.ZeroFill}
	name := c.QueryParam("view")
	if name == "" {
		name = "default"
	}
	v, ok := views[name]
	if !ok {
		return q, "view takes one of: " + strings.Join(viewNames(), ", ")
	}
	kinds := monitoring.SubKinds(f.TargetKind())
	if v.subTargetsOnly && len(kinds) == 0 {
		return q, "view " + name + " needs a field with sub-targets; " + f.Name + " has one value per VM"
	}
	n := defaultTopN
	if s := c.QueryParam("n"); s != "" {
		var err error
		if n, err = strconv.Atoi(s); err != nil || n <= 0 {
			return q, "n must be a positive number"
		}
	}
	for _, kind := range kinds {
		if value := c.QueryParam(kind); value != "" {
			if q.Sub == nil {
				q.Sub = map[string]string{}
			}
			q.Sub[kind] = value
		}
	}
	for _, kind := range []string{monitoring.TargetDisk, monitoring.TargetMount, monitoring.TargetInterface, monitoring.TargetGPU, monitoring.TargetMIG, monitoring.TargetProcess} {
		if c.QueryParam(kind) != "" && !slices.Contains(kinds, kind) {
			return q, f.Name + " is not per " + kind
		}
	}
	parse := func(param string) (time.Time, string) {
		s := c.QueryParam(param)
		if s == "" {
			return time.Time{}, ""
		}
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return time.Time{}, param + " must be an RFC 3339 time such as 2026-01-01T00:00:00Z"
		}
		return t, ""
	}
	var msg string
	if q.Start, msg = parse("from"); msg != "" {
		return q, msg
	}
	if q.End, msg = parse("to"); msg != "" {
		return q, msg
	}
	if s := c.QueryParam("step"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return q, "step must be a positive duration such as 1m"
		}
		if q.Start.IsZero() || q.End.IsZero() || !q.End.After(q.Start) {
			return q, "a graph needs from before to"
		}
		q.Step = d
	}
	v.apply(f, &q, n)
	return q, ""
}
