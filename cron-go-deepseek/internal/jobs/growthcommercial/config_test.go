package growthcommercial

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/platform"
)

type growthCommercialTestClock struct{ now time.Time }

func (c *growthCommercialTestClock) Now() time.Time                         { return c.now }
func (c *growthCommercialTestClock) After(d time.Duration) <-chan time.Time { return time.After(0) }
func (c *growthCommercialTestClock) Sleep(ctx context.Context, d time.Duration) error {
	return ctx.Err()
}

func growthCommercialTestVars(extra map[string]string) platform.MapVars {
	base := map[string]string{
		"GROWTH_URL":          "http://dima-growth:3212",
		"GROWTH_BUSINESS_KEY": strings.Repeat("b", 40),
		"GROWTH_HMAC_KEY":     strings.Repeat("h", 40),
	}
	for k, v := range extra {
		if v == "" {
			delete(base, k)
		} else {
			base[k] = v
		}
	}
	return platform.MapVars(base)
}

func TestGrowthCommercialConfigInertAndValidation(t *testing.T) {
	// No business key: inert even with a broken URL and other role keys.
	inert := platform.MapVars{"GROWTH_URL": "not a url", "GROWTH_INGEST_KEY": strings.Repeat("i", 40)}
	cfg, err := loadConfig(inert)
	if err != nil || !cfg.Inert {
		t.Fatalf("expected inert: cfg=%+v err=%v", cfg, err)
	}
	emptyBusiness := platform.MapVars{"GROWTH_BUSINESS_KEY": "", "GROWTH_HMAC_KEY": strings.Repeat("h", 40)}
	cfg, err = loadConfig(emptyBusiness)
	if err != nil || !cfg.Inert {
		t.Fatalf("empty business key must be inert: cfg=%+v err=%v", cfg, err)
	}
	ok, err := loadConfig(growthCommercialTestVars(nil))
	if err != nil || ok.Inert {
		t.Fatalf("valid env: cfg=%+v err=%v", ok, err)
	}
	invalid := []platform.MapVars{
		growthCommercialTestVars(map[string]string{"GROWTH_URL": "http://localhost:3212"}),
		growthCommercialTestVars(map[string]string{"GROWTH_BUSINESS_KEY": strings.Repeat("b", 31)}),
		growthCommercialTestVars(map[string]string{"GROWTH_BUSINESS_KEY": strings.Repeat("b", 33) + " "}),
		growthCommercialTestVars(map[string]string{"GROWTH_HMAC_KEY": strings.Repeat("h", 31)}),
		growthCommercialTestVars(map[string]string{"GROWTH_HMAC_KEY": ""}),
		growthCommercialTestVars(map[string]string{"GROWTH_HMAC_KEY": strings.Repeat("b", 40)}),
	}
	for _, extraRole := range []string{"INGEST", "ADMIN_READ", "READ", "ERASE", "PREFERENCES", "PRODUCT", "SIGNALS"} {
		invalid = append(invalid, growthCommercialTestVars(map[string]string{"GROWTH_" + extraRole + "_KEY": strings.Repeat("r", 40)}))
	}
	for i, vars := range invalid {
		if _, err := loadConfig(vars); err == nil || err.Error() != "invalid growth commercial credentials" {
			t.Fatalf("case %d: expected credential error, got %v", i, err)
		}
	}
	// Each role key alone besides the commercial pair invalidates; an empty
	// value is falsy and therefore ignored.
	if _, err := loadConfig(growthCommercialTestVars(map[string]string{"GROWTH_INGEST_KEY": ""})); err != nil {
		t.Fatalf("empty other role key must be ignored: %v", err)
	}
}

type growthCommercialTestMongo struct {
	calls  []string
	result *mongo.Database
	err    error
}

func (m *growthCommercialTestMongo) Database(ctx context.Context, caller string) (*mongo.Database, error) {
	m.calls = append(m.calls, caller)
	return m.result, m.err
}

func TestGrowthCommercialSetupInertDoesNotConnect(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	mongoFake := &growthCommercialTestMongo{err: errors.New("must not connect")}
	env := &platform.Env{
		Vars:  platform.MapVars{"GROWTH_INGEST_KEY": strings.Repeat("i", 40)},
		Clock: &growthCommercialTestClock{now: now},
		Mongo: mongoFake,
	}
	runtime, err := setup(context.Background(), env)
	if err != nil || runtime == nil {
		t.Fatalf("inert setup: runtime=%v err=%v", runtime, err)
	}
	if len(mongoFake.calls) != 0 {
		t.Fatalf("inert setup connected to Mongo: %v", mongoFake.calls)
	}
	outcome, err := runtime.Pass(context.Background())
	if err != nil || outcome.Events != 0 || outcome.Failed {
		t.Fatalf("inert pass: %+v %v", outcome, err)
	}
	if delay := runtime.Delay(outcome, nil); delay != 60*time.Second {
		t.Fatalf("inert delay = %s", delay)
	}
	if runtime.Health != nil {
		t.Fatal("inert worker must not report a health probe")
	}
}

func TestGrowthCommercialSetupConfiguredConnectsAndValidates(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	env := &platform.Env{
		Vars:  growthCommercialTestVars(nil),
		Clock: &growthCommercialTestClock{now: now},
	}
	if _, err := setup(context.Background(), env); err == nil {
		t.Fatal("configured setup without Mongo must fail")
	}
	mongoFake := &growthCommercialTestMongo{err: errors.New("db down")}
	env.Mongo = mongoFake
	if _, err := setup(context.Background(), env); err == nil {
		t.Fatal("database connection failure must fail startup")
	}
	if len(mongoFake.calls) != 1 || mongoFake.calls[0] != "growth-commercial" {
		t.Fatalf("mongo caller = %v", mongoFake.calls)
	}
	badEnv := &platform.Env{
		Vars:  growthCommercialTestVars(map[string]string{"GROWTH_URL": "http://other:3212"}),
		Clock: &growthCommercialTestClock{now: now},
		Mongo: &growthCommercialTestMongo{err: errors.New("must not connect")},
	}
	if _, err := setup(context.Background(), badEnv); err == nil {
		t.Fatal("invalid credentials must fail startup")
	}
	if len(badEnv.Mongo.(*growthCommercialTestMongo).calls) != 0 {
		t.Fatal("credential validation must happen before connecting")
	}
}
