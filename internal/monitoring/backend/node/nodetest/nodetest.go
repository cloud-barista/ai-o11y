// Package nodetest serves made-up storage components to the health checks'
// tests, by host name, without a network.
package nodetest

import (
	"errors"
	"net/http"
	"net/http/httptest"
)

// Net routes a request to the handler of its host ("vmagent-1:8429"). A host
// it has no handler for refuses the connection, as a stopped component does.
type Net map[string]http.Handler

// RoundTrip implements http.RoundTripper.
func (n Net) RoundTrip(r *http.Request) (*http.Response, error) {
	h, ok := n[r.URL.Host]
	if !ok {
		return nil, errors.New("connection refused")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

// Component answers its health path and /metrics with text.
func Component(healthPath, metrics string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case healthPath:
			_, _ = w.Write([]byte("OK"))
		case "/metrics":
			_, _ = w.Write([]byte(metrics))
		default:
			http.NotFound(w, r)
		}
	})
}

// Unhealthy answers /metrics but fails its health path, as a Sidecar whose
// Prometheus is gone does.
func Unhealthy(metrics string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" {
			_, _ = w.Write([]byte(metrics))
			return
		}
		http.Error(w, "not ready", http.StatusServiceUnavailable)
	})
}
