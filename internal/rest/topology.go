package rest

import (
	_ "embed"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"

	"github.com/cloud-barista/ai-o11y/internal/model"
	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/health"
)

var msgNoHealth = model.SimpleMsg{Message: "Health check is not running: it needs the database and the metrics backend"}

// snapshot is the rows of the last health check, VM names taken from the
// target table when they are read, not when they were checked.
type snapshot struct {
	at    time.Time
	nodes []model.ComponentStatus
	links []model.LinkStatus
}

// loadHealth reads the last health check. It answers the request itself and
// returns false when there is nothing to read.
func (h *handler) loadHealth(c echo.Context) (snapshot, bool, error) {
	if h.Health == nil {
		return snapshot{}, false, c.JSON(http.StatusServiceUnavailable, msgNoHealth)
	}
	ctx := c.Request().Context()
	rows, err := h.Health.Load(ctx)
	if err != nil {
		log.Error().Err(err).Msg("Failed to read health rows")
		return snapshot{}, false, c.JSON(http.StatusInternalServerError, model.SimpleMsg{Message: "Health read failed"})
	}
	if len(rows) == 0 {
		return snapshot{}, false, c.JSON(http.StatusServiceUnavailable, model.SimpleMsg{Message: "No health check has run yet"})
	}
	names := map[string]string{}
	if h.Targets != nil {
		if ts, err := h.Targets.Select(ctx, nil); err == nil {
			for _, t := range ts {
				names[monitoring.ComponentID(monitoring.ComponentVM, t.EntityID)] = t.Name
			}
		}
	}
	var series map[string][]health.Point
	if h.HealthCheck != nil {
		series = h.HealthCheck.Series()
	}
	var s snapshot
	for _, r := range rows {
		if r.CheckedAt.After(s.at) {
			s.at = r.CheckedAt
		}
		if r.Kind == health.KindLink {
			s.links = append(s.links, model.LinkStatus{From: r.From, To: r.To, Status: string(r.Status), Reason: r.Reason, Since: r.Since})
			continue
		}
		n := model.ComponentStatus{
			ID: r.ID, Kind: r.Kind, Type: r.Type, Name: r.Name, Status: string(r.Status), Reason: r.Reason,
			Since: r.Since, CheckedAt: r.CheckedAt, Detail: r.Detail,
		}
		for _, p := range series[r.ID] {
			n.Rates = append(n.Rates, model.RatePoint{T: p.T, V: p.Rate, Gap: p.Gap})
		}
		if name := names[r.ID]; name != "" {
			n.Name = name
		}
		s.nodes = append(s.nodes, n)
	}
	// A link is down while an end of it is. The checks run on their own
	// intervals: a link the slower one saved as up follows a component the
	// faster one found down at once.
	status := map[string]string{}
	for _, n := range s.nodes {
		status[n.ID] = n.Status
	}
	for i, l := range s.links {
		if l.Status == string(monitoring.StatusDown) {
			continue
		}
		if status[l.From] == string(monitoring.StatusDown) || status[l.To] == string(monitoring.StatusDown) {
			s.links[i].Status, s.links[i].Reason = string(monitoring.StatusDown), "an end is down"
		}
	}
	order := map[string]int{
		monitoring.ComponentVM: 0, monitoring.ComponentWrite: 1, monitoring.ComponentRelay: 2, monitoring.ComponentStore: 3,
		monitoring.ComponentRead: 4, monitoring.ComponentQuery: 5, monitoring.ComponentOther: 6,
	}
	slices.SortFunc(s.nodes, func(a, b model.ComponentStatus) int {
		if d := order[a.Kind] - order[b.Kind]; d != 0 {
			return d
		}
		return strings.Compare(a.ID, b.ID)
	})
	slices.SortFunc(s.links, func(a, b model.LinkStatus) int {
		if d := strings.Compare(a.From, b.From); d != 0 {
			return d
		}
		return strings.Compare(a.To, b.To)
	})
	return s, true, nil
}

// RestGetHealth godoc
// @ID GetHealth
// @Summary Get the monitoring health summary
// @Description Summarize the last health check: the components of each kind (VM collectors, write addresses, relays, storage nodes, readers, query addresses) by status, and the ones that are down or unknown. The checks run on an interval and save what they found; this reads that, it does not ask the storage.
// @Tags [Health] Monitoring Health
// @Produce json
// @Success 200 {object} model.HealthResp
// @Failure 500 {object} model.SimpleMsg
// @Failure 503 {object} model.SimpleMsg "Health check not running or not run yet"
// @Security BearerAuth
// @Failure 401 {object} model.SimpleMsg "Missing or wrong bearer token"
// @Router /health [get]
func (h *handler) RestGetHealth(c echo.Context) error {
	s, ok, err := h.loadHealth(c)
	if !ok {
		return err
	}
	resp := model.HealthResp{Status: string(monitoring.StatusUp), CheckedAt: s.at, Counts: map[string]map[string]int{}, Problems: []model.ComponentStatus{}}
	for _, n := range s.nodes {
		if resp.Counts[n.Kind] == nil {
			resp.Counts[n.Kind] = map[string]int{}
		}
		resp.Counts[n.Kind][n.Status]++
		switch monitoring.Status(n.Status) {
		case monitoring.StatusDown:
			resp.Status = string(monitoring.StatusDown)
			resp.Problems = append(resp.Problems, n)
		case monitoring.StatusUnknown:
			if resp.Status == string(monitoring.StatusUp) {
				resp.Status = string(monitoring.StatusUnknown)
			}
			resp.Problems = append(resp.Problems, n)
		}
	}
	return c.JSON(http.StatusOK, resp)
}

// RestGetTopology godoc
// @ID GetTopology
// @Summary Get the monitoring topology
// @Description Return the monitoring path as a graph from the last health check: its components in columns in the order data flows (VM collectors, write addresses, relays, storage nodes, readers, query addresses), the connections between them that a component or configuration names as links, each with its status and since when, the recent rates of received samples, and the latest status changes. A storage node counts as down when its health address does not answer or samples stop arriving at it.
// @Tags [Health] Monitoring Health
// @Produce json
// @Success 200 {object} model.TopologyResp
// @Failure 500 {object} model.SimpleMsg
// @Failure 503 {object} model.SimpleMsg
// @Security BearerAuth
// @Failure 401 {object} model.SimpleMsg "Missing or wrong bearer token"
// @Router /topology [get]
func (h *handler) RestGetTopology(c echo.Context) error {
	s, ok, err := h.loadHealth(c)
	if !ok {
		return err
	}
	resp := model.TopologyResp{CheckedAt: s.at, Nodes: s.nodes, Links: s.links, Events: []model.HealthEvent{}}
	if resp.Links == nil {
		resp.Links = []model.LinkStatus{}
	}
	events, err := h.Health.Events(c.Request().Context(), topologyEvents)
	if err != nil {
		log.Error().Err(err).Msg("Failed to read health events")
		return c.JSON(http.StatusInternalServerError, model.SimpleMsg{Message: "Health read failed"})
	}
	for _, e := range events {
		resp.Events = append(resp.Events, model.HealthEvent{
			At: e.At, ID: e.ID, Kind: e.Kind, Name: e.Name, From: string(e.From), To: string(e.To), Reason: e.Reason,
		})
	}
	return c.JSON(http.StatusOK, resp)
}

// topologyEvents is how many of the latest status changes the topology
// carries.
const topologyEvents = 100

//go:embed ui/topology.html
var topologyPage []byte

// RestGetTopologyPage serves the temporary topology page. The page itself is
// open; it asks for the API token and calls /topology with it.
func RestGetTopologyPage(c echo.Context) error {
	return c.Blob(http.StatusOK, "text/html; charset=utf-8", topologyPage)
}
