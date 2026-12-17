package growthdelivery

import (
	"time"

	"dimacron/internal/integrations/growth"
	"dimacron/internal/platform"
)

const (
	workerName    = "growth-delivery"
	prefix        = "growth_delivery"
	batchMetric   = "batch_events"
	dryRunText    = "Growth delivery: leased runtime events to the private growth engine"
	mongoCaller   = "growth-delivery"
	watchdogDelay = 75 * time.Second
	inertDelay    = 60 * time.Second
	retryDelay    = 5 * time.Second
)

// Config is the parsed role-exclusive growth-delivery configuration.
type Config struct {
	Inert     bool
	URL       string
	IngestKey string
}

func loadConfig(vars platform.Vars) (Config, error) {
	parsed, err := growth.ParseDeliveryEnv(vars)
	if err != nil {
		return Config{}, err
	}
	return Config{Inert: parsed.Inert, URL: parsed.URL, IngestKey: parsed.IngestKey}, nil
}
