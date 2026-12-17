package growthdelivery

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var errUnavailable = errors.New("offline database unavailable")

type offlineMongo struct{ caller string }

func (db *offlineMongo) Database(_ context.Context, caller string) (*mongo.Database, error) {
	db.caller = caller
	return nil, errUnavailable
}

func workerEnv(t *testing.T, vars core.MapVars, args ...string) (*core.Env, *offlineMongo) {
	t.Helper()
	env := core.NewEnv(args)
	db := &offlineMongo{}
	env.Vars, env.Mongo, env.HTTP, env.Redis = vars, db, nil, nil
	t.Cleanup(func() {
		if err := env.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return env, db
}

func TestDryRunSkipsSetup(t *testing.T) {
	env, db := workerEnv(t, core.MapVars{"GROWTH_INGEST_KEY": strings.Repeat("i", 32)}, "--dry-run", "--once")
	var output bytes.Buffer
	env.Stdout = &output
	if err := Run(t.Context(), env); err != nil || output.String() != "Growth delivery: leased runtime events to the private growth engine\n" || db.caller != "" {
		t.Fatal("dry run must print only the description without configuration or I/O")
	}
}

func TestCredentialBoundaryAndStartupFailure(t *testing.T) {
	valid := core.MapVars{"GROWTH_URL": "http://dima-growth:3212", "GROWTH_INGEST_KEY": strings.Repeat("i", 32)}
	invalid := []core.MapVars{
		{"GROWTH_URL": ""}, {"GROWTH_URL": "http://dima-growth:3212/"},
		{"GROWTH_INGEST_KEY": ""},
	}
	for _, role := range strings.Fields("HMAC BUSINESS ADMIN_READ READ ERASE PREFERENCES PRODUCT SIGNALS") {
		invalid = append(invalid, core.MapVars{"GROWTH_" + role + "_KEY": "unexpected"})
	}
	for i, changes := range invalid {
		vars := maps.Clone(valid)
		maps.Copy(vars, changes)
		env, db := workerEnv(t, vars, "--once")
		if err := Run(t.Context(), env); !errors.Is(err, core.ErrStartup) || db.caller != "" {
			t.Fatalf("invalid role configuration %d must be rejected before Mongo", i)
		}
	}
	env, db := workerEnv(t, valid, "--once")
	err := Run(t.Context(), env)
	if !errors.Is(err, core.ErrStartup) || !errors.Is(err, errUnavailable) || db.caller != "growth-delivery" {
		t.Fatal("valid isolated credentials must propagate the injected database failure")
	}
}

type stopClock struct {
	core.RealClock
	cancel    context.CancelFunc
	wait      time.Duration
	watchdogs int
}

func (c *stopClock) Sleep(_ context.Context, d time.Duration) error {
	c.wait = d
	c.cancel()
	return context.Canceled
}
func (c *stopClock) After(d time.Duration) <-chan time.Time {
	if d == 75*time.Second {
		c.watchdogs++
	}
	return c.RealClock.After(d)
}

func TestUnconfiguredWorkerPacing(t *testing.T) {
	vars := core.MapVars{}
	once, db := workerEnv(t, vars, "--once")
	if err := Run(t.Context(), once); err != nil || db.caller != "" {
		t.Fatal("unconfigured --once must be inert")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	env, db := workerEnv(t, vars)
	clock := &stopClock{cancel: cancel}
	env.Clock = clock
	if err := Run(ctx, env); err != nil || db.caller != "" || clock.wait != time.Minute || clock.watchdogs != 2 {
		t.Fatal("expected guarded setup and one idle pass with a 60-second delay")
	}
}
