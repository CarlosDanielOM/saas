package growthcommercial

import (
	"time"

	"dimacron/internal/integrations/growth"
	"dimacron/internal/platform"
)

const (
	workerName   = "growth-commercial"
	prefix       = "growth_commercial"
	batchMetric  = "batch_events"
	dryRunText   = "Growth commercial: Polar billing journal and AI credit receipts to the private growth engine (read only)"
	mongoCaller  = "growth-commercial"
	passBudget   = 12 * time.Second
	watchdog     = 90 * time.Second
	passRetry    = 5 * time.Second
	idleDelay    = 10 * time.Second
	haltDelay    = 300 * time.Second
	maxBackoff   = 300 * time.Second
	unconfigured = 60 * time.Second
)

type commercialConfig struct {
	Inert bool
}

func loadConfig(vars platform.Vars) (commercialConfig, error) {
	parsed, err := growth.ParseCommercialEnv(vars)
	if err != nil {
		return commercialConfig{}, err
	}
	return commercialConfig{Inert: parsed.Inert}, nil
}
