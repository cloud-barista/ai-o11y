package rest

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/cloud-barista/ai-o11y/internal/deploy"
	"github.com/cloud-barista/ai-o11y/internal/model"
)

// openPaths are reachable without a token: readiness probes carry no
// credentials, and the topology page holds no data (it asks for the token
// and sends it with its API calls).
var openPaths = []string{BasePath + "/readyz", BasePath + "/ui/topology", BasePath + "/agent/binary/:platform"}

// runTokenRoutes are the routes an install run's VM reads, which also take a
// run token (deploy.Tokens), by method and matched path.
var runTokenRoutes = map[string]bool{
	"POST " + BasePath + "/targets":                          true,
	"GET " + BasePath + "/targets/:targetId/collectorConfig": true,
	"GET " + BasePath + "/agent/secrets":                     true,
}

// openPrefixes are the open path trees. The Swagger UI loads its assets from
// here and asks for the token rather than holding it.
var openPrefixes = []string{BasePath + "/api/"}

// RequireBearer rejects a request that does not carry
// "Authorization: Bearer <token>" with 401. An empty token turns the check off.
// On the routes an install run reads, a live run token from runs is taken
// too; on a target's route, only one issued for that target.
func RequireBearer(token string, runs *deploy.Tokens) echo.MiddlewareFunc {
	open := map[string]bool{}
	for _, path := range openPaths {
		open[path] = true
	}
	want := []byte(token)

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		if token == "" {
			return next
		}
		return func(c echo.Context) error {
			// The route the router matched (its pattern, such as
			// /aio11y/agent/binary/:platform), so an encoded path cannot read
			// as open here and reach a protected route there.
			if isOpen(c.Path(), open) {
				return next(c)
			}
			got := bearerToken(c.Request())
			if runs != nil && runTokenRoutes[c.Request().Method+" "+c.Path()] {
				if target, ok := runs.Valid(got); ok && (c.Param("targetId") == "" || c.Param("targetId") == target) {
					return next(c)
				}
			}
			if subtle.ConstantTimeCompare(got, want) != 1 {
				c.Response().Header().Set(echo.HeaderWWWAuthenticate, "Bearer")
				return c.JSON(http.StatusUnauthorized, model.SimpleMsg{Message: "Unauthorized"})
			}
			return next(c)
		}
	}
}

func isOpen(path string, open map[string]bool) bool {
	if open[path] {
		return true
	}
	for _, prefix := range openPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// bearerToken returns the credentials of a Bearer Authorization header, or nil.
func bearerToken(r *http.Request) []byte {
	scheme, credentials, ok := strings.Cut(r.Header.Get(echo.HeaderAuthorization), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return nil
	}
	return []byte(strings.TrimSpace(credentials))
}
