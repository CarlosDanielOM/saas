package growthdelivery

import (
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestConfigAndSpecIdentity(t *testing.T) {
	cfg, err := loadConfig(platform.MapVars{})
	if err != nil || !cfg.Inert {
		t.Fatalf("unconfigured = %+v, %v", cfg, err)
	}
	ingest := strings.Repeat("i", 32)
	cfg, err = loadConfig(platform.MapVars{"GROWTH_URL": "http://dima-growth:3212", "GROWTH_INGEST_KEY": ingest})
	if err != nil || cfg.Inert || cfg.URL != "http://dima-growth:3212" || cfg.IngestKey != ingest {
		t.Fatalf("delivery config = %+v, %v", cfg, err)
	}
	bad := []platform.MapVars{
		{"GROWTH_URL": "http://other:3212", "GROWTH_INGEST_KEY": ingest},
		{"GROWTH_URL": "http://dima-growth:3212"},
		{"GROWTH_INGEST_KEY": ingest},
		{"GROWTH_URL": "http://dima-growth:3212", "GROWTH_INGEST_KEY": ingest, "GROWTH_HMAC_KEY": strings.Repeat("h", 32)},
		{"GROWTH_URL": "http://dima-growth:3212", "GROWTH_INGEST_KEY": ingest, "GROWTH_SIGNALS_KEY": strings.Repeat("s", 32)},
	}
	for i, vars := range bad {
		if _, err := loadConfig(vars); err == nil || err.Error() != "invalid growth delivery credentials" {
			t.Fatalf("bad config %d = %v", i, err)
		}
	}
	if workerName != "growth-delivery" || prefix != "growth_delivery" || batchMetric != "batch_events" {
		t.Fatalf("identity = %q %q %q", workerName, prefix, batchMetric)
	}
	if dryRunText != "Growth delivery: leased runtime events to the private growth engine" {
		t.Fatalf("dry run = %q", dryRunText)
	}
	if watchdogDelay != 75*time.Second || inertDelay != 60*time.Second || retryDelay != 5*time.Second {
		t.Fatalf("delays = %s %s %s", watchdogDelay, inertDelay, retryDelay)
	}
	if mongoCaller != "growth-delivery" {
		t.Fatalf("mongo caller = %q", mongoCaller)
	}
}
