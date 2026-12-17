package followdefense

import (
	"bytes"
	"encoding/json"
	"testing"

	"dimacron/internal/core"
)

func TestDryRunWithoutProviders(t *testing.T) {
	var out bytes.Buffer
	env := &core.Env{Stdout: &out, Args: []string{"--dry-run", "--once"}, Vars: core.MapVars{
		"FOLLOW_DEFENSE_WORKER_INTERVAL_MS": "1", "FOLLOW_DEFENSE_WORKER_LOCK_KEY": "café:🌍",
		"FOLLOW_DEFENSE_WORKER_LOCK_RETRY_MS": "2", "FOLLOW_DEFENSE_WORKER_LOCK_TTL_SECONDS": "3"}}
	if err := Run(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Worker string
		Config config
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Worker != "follow_defense" || result.Config != (config{250, true, true, "café:🌍", 30, 1000, "development"}) {
		t.Fatal(result)
	}
}
