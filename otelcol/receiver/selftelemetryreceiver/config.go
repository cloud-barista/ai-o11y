package selftelemetryreceiver

import (
	"errors"
	"net/url"
	"time"

	"go.opentelemetry.io/collector/scraper/scraperhelper"
)

// Config is the receiver's configuration.
type Config struct {
	scraperhelper.ControllerConfig `mapstructure:",squash"`
	// Endpoint is the telemetry's Prometheus endpoint, such as
	// "http://127.0.0.1:18890/metrics".
	Endpoint string `mapstructure:"endpoint"`
	// Metrics are the families to keep, by the names the endpoint serves
	// ("otelcol_exporter_sent_metric_points"; a counter's name matches with
	// or without _total); empty keeps all.
	Metrics []string `mapstructure:"metrics"`
}

// Validate implements component.ConfigValidator.
func (c *Config) Validate() error {
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("endpoint must be an http URL")
	}
	if c.CollectionInterval <= 0 {
		return errors.New("collection_interval must be positive")
	}
	return nil
}

func createDefaultConfig() *Config {
	cc := scraperhelper.NewDefaultControllerConfig()
	cc.CollectionInterval = 30 * time.Second
	cc.Timeout = 5 * time.Second
	return &Config{ControllerConfig: cc, Endpoint: "http://127.0.0.1:8888/metrics"}
}
