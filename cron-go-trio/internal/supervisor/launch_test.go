package supervisor

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"dimacron/internal/core"
	"dimacron/internal/registry"
)

func lookupEnv(env []string, key string) (string, int) {
	value, count := "", 0
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			value, count = v, count+1
		}
	}
	return value, count
}

func TestGrowthSecretsAreSplitByRole(t *testing.T) {
	base := []string{"GROWTH_HMAC_KEY=producer", "GROWTH_INGEST_KEY=delivery", "GROWTH_BUSINESS_KEY=commerce",
		"GROWTH_URL=private", "OTHER_SETTING=preserved", "CRON_SUPERVISOR=wrong", "CRON_WORKER_NAME=wrong",
		"GROWTH_URL=duplicate", "NO_EQUALS_SIGN", "NAME=κόσμε 🎉"}
	original := slices.Clone(base)
	for _, w := range registry.All() {
		env := childEnv(base, w.Name)
		delivery, commercial := w.Name == "growth-delivery", w.Name == "growth-commercial"
		check := func(key, want string, present bool) {
			got, count := lookupEnv(env, key)
			if present && (count != 1 || got != want) || !present && count != 0 {
				t.Errorf("%s: %s = %q x%d, want present=%v %q", w.Name, key, got, count, present, want)
			}
		}
		check("GROWTH_HMAC_KEY", "producer", !delivery)
		check("GROWTH_INGEST_KEY", "delivery", delivery)
		check("GROWTH_BUSINESS_KEY", "commerce", commercial)
		if got, count := lookupEnv(env, "GROWTH_URL"); (delivery || commercial) != (count == 2) || (count == 2 && got != "duplicate") {
			t.Errorf("%s: GROWTH_URL x%d", w.Name, count)
		}
		check("OTHER_SETTING", "preserved", true)
		check("NAME", "κόσμε 🎉", true)
		check("CRON_SUPERVISOR", "true", true)
		check("CRON_WORKER_NAME", w.Name, true)
		if !slices.Contains(env, "NO_EQUALS_SIGN") {
			t.Errorf("%s: dropped an entry without '='", w.Name)
		}
	}
	if !slices.Equal(base, original) {
		t.Fatal("childEnv modified the supervisor environment")
	}
}

func TestCommandFlagsFollowTSOrder(t *testing.T) {
	w := core.Worker{Name: "goals"}
	for _, tc := range []struct {
		cfg  Config
		args []string
	}{
		{Config{}, []string{"--worker=goals"}},
		{Config{Once: true}, []string{"--worker=goals", "--once"}},
		{Config{DryRun: true}, []string{"--worker=goals", "--dry-run"}},
		{Config{Once: true, DryRun: true}, []string{"--worker=goals", "--dry-run", "--once"}},
	} {
		c := buildCommand("/app/cron", nil, w, tc.cfg)
		if c.Path != "/app/cron" || !slices.Equal(c.Args, tc.args) {
			t.Errorf("%+v: %+v", tc.cfg, c)
		}
	}
}

func TestWorkerArgSelectsChildModeStrictly(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		name  string
		child bool
		fail  bool
	}{
		{nil, "", false, false},
		{[]string{"--once", "--dry-run"}, "", false, false},
		{[]string{"--worker=timer", "--once"}, "timer", true, false},
		{[]string{"--worker=domain-events", "--consumer=chat-announcements-v1"}, "domain-events", true, false},
		{[]string{"--worker="}, "", false, true},
		{[]string{"--worker", "timer"}, "", false, true},
		{[]string{"--worker=timer", "--worker=goals"}, "", false, true},
		{[]string{"--consumer=polar-gifts-v1"}, "", false, true},
		{[]string{"--consumer"}, "", false, true},
		{[]string{"--worker=timer", "--consumer=chat-announcements-v1"}, "", false, true},
	} {
		name, child, err := workerArg(tc.args)
		if name != tc.name || child != tc.child || (err != nil) != tc.fail {
			t.Errorf("%q: %q %v %v", tc.args, name, child, err)
		}
	}
}

func TestChildModeRunsOnlyTheNamedWorker(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "ctx")
	env := &core.Env{Args: []string{"--worker=goals", "--once"}}
	boom := errors.New("worker failed")
	var ran []string
	lookup := func(name string) (core.Worker, bool) {
		if name != "goals" {
			return core.Worker{}, false
		}
		return core.Worker{Name: name, Run: func(got context.Context, e *core.Env) error {
			if got.Value(key{}) != "ctx" || e != env {
				t.Error("child did not receive the process context and env")
			}
			ran = append(ran, name)
			return boom
		}}, true
	}
	if err := runChild(ctx, env, "goals", lookup); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if err := runChild(ctx, env, "unknown", lookup); err == nil || !strings.Contains(err.Error(), `"unknown"`) {
		t.Fatalf("unknown worker: %v", err)
	}
	if !slices.Equal(ran, []string{"goals"}) {
		t.Fatalf("ran = %v", ran)
	}
	if err := Run(ctx, &core.Env{Args: []string{"--worker=no-such-worker"}}); err == nil {
		t.Fatal("Run accepted an unregistered worker")
	}
	if err := Run(ctx, &core.Env{Args: []string{"--consumer=x"}}); err == nil {
		t.Fatal("Run started a supervisor for a consumer flag")
	}
}
