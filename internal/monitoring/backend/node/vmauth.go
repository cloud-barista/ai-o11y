package node

import (
	"fmt"
	"os"
	"regexp"
	"slices"

	"go.yaml.in/yaml/v3"
)

// Gateway is what a vmauth configuration routes to: the base addresses of
// the components behind it, split by whether the route carries writes or
// queries.
type Gateway struct {
	Write []string
	Query []string
}

// vmauthRoute is one route of a vmauth configuration
// (https://docs.victoriametrics.com/victoriametrics/vmauth/).
type vmauthRoute struct {
	SrcPaths  []string `yaml:"src_paths"`
	URLPrefix any      `yaml:"url_prefix"`
}

type vmauthUser struct {
	Username  string        `yaml:"username"`
	URLPrefix any           `yaml:"url_prefix"`
	URLMap    []vmauthRoute `yaml:"url_map"`
}

type vmauthConfig struct {
	Users            []vmauthUser `yaml:"users"`
	UnauthorizedUser *vmauthUser  `yaml:"unauthorized_user"`
}

// writePath matches the source paths of a route that carries writes: the
// OTLP and remote write paths of VictoriaMetrics and Prometheus.
var writePath = regexp.MustCompile(`opentelemetry|otlp|/v1/metrics|/write|/insert|/import`)

// metricsPath matches routes for metrics. A gateway that also routes logs or
// traces names them under their own paths; those routes are left out.
var otherSignal = regexp.MustCompile(`(?i)/logs|/traces|/insert/opentelemetry/v1/(logs|traces)|jaeger|loki|elasticsearch`)

// ReadVMAuth reads the vmauth configuration file at path.
func ReadVMAuth(path string) (Gateway, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Gateway{}, err
	}
	return ParseVMAuth(raw)
}

// ParseVMAuth reads a vmauth configuration. A route whose source paths are
// write paths routes writes; any other route of metrics routes queries. A
// user with a url_prefix and no url_map routes both ways, so its addresses
// are in both lists.
func ParseVMAuth(raw []byte) (Gateway, error) {
	var cfg vmauthConfig
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return Gateway{}, fmt.Errorf("vmauth configuration: %w", err)
	}
	var g Gateway
	add := func(list *[]string, prefix any) {
		for _, u := range prefixes(prefix) {
			if b := Base(u); b != "" && !slices.Contains(*list, b) {
				*list = append(*list, b)
			}
		}
	}
	users := cfg.Users
	if cfg.UnauthorizedUser != nil {
		users = append(users, *cfg.UnauthorizedUser)
	}
	for _, u := range users {
		if u.URLPrefix != nil && len(u.URLMap) == 0 {
			add(&g.Write, u.URLPrefix)
			add(&g.Query, u.URLPrefix)
		}
		for _, r := range u.URLMap {
			switch kind := routeKind(r.SrcPaths); kind {
			case "write":
				add(&g.Write, r.URLPrefix)
			case "query":
				add(&g.Query, r.URLPrefix)
			}
		}
	}
	return g, nil
}

// routeKind is "write" or "query" for a route of metrics, "" for one of
// another signal.
func routeKind(paths []string) string {
	for _, p := range paths {
		if otherSignal.MatchString(p) {
			return ""
		}
	}
	for _, p := range paths {
		if writePath.MatchString(p) {
			return "write"
		}
	}
	return "query"
}

// prefixes is a url_prefix as a list: vmauth takes one address or several.
func prefixes(v any) []string {
	switch p := v.(type) {
	case string:
		return []string{p}
	case []any:
		out := make([]string, 0, len(p))
		for _, e := range p {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
