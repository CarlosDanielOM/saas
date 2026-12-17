package growth

import (
	"context"
	"sync"
	"time"

	"dimacron/internal/platform"
)

// Growth commercial credentials and Client methods for the growth-commercial
// worker. Only GROWTH_BUSINESS_KEY turns the projection on; local and isolated
// installations stay inert without touching any database.

var _ platform.Growth = (*Client)(nil)

var commercialOtherGrowthRoles = []string{
	"INGEST", "ADMIN_READ", "READ", "ERASE", "PREFERENCES", "PRODUCT", "SIGNALS",
}

type CommercialEnvConfig struct {
	Inert       bool
	URL         string
	BusinessKey string
	HMACKey     string
}

// ParseCommercialEnv validates the commercial worker's role-exclusive
// environment. It preserves the TypeScript order and exact inert rule: an
// absent/empty GROWTH_BUSINESS_KEY is inert regardless of other variables.
func ParseCommercialEnv(vars platform.Vars) (CommercialEnvConfig, error) {
	if vars == nil {
		return CommercialEnvConfig{Inert: true}, nil
	}
	businessKey := vars.Get("GROWTH_BUSINESS_KEY")
	if businessKey == "" {
		return CommercialEnvConfig{Inert: true}, nil
	}
	url := vars.Get("GROWTH_URL")
	hmacKey := vars.Get("GROWTH_HMAC_KEY")
	invalid := url != ExpectedGrowthURL || !ValidRoleToken(businessKey) || hmacKey == "" || len([]byte(hmacKey)) < minHMACKeyBytes || hmacKey == businessKey
	if !invalid {
		for _, role := range commercialOtherGrowthRoles {
			if HasRoleKey(vars, role) {
				invalid = true
				break
			}
		}
	}
	if invalid {
		return CommercialEnvConfig{}, newGrowthError("invalid growth commercial credentials")
	}
	return CommercialEnvConfig{URL: url, BusinessKey: businessKey, HMACKey: hmacKey}, nil
}

type commercialClientRuntime struct {
	mu     sync.Mutex
	store  *commercialMongoStore
	sync   *commercialSync
	closed bool
}

var commercialClientRuntimes sync.Map // map[*Client]*commercialClientRuntime

func commercialRuntimeFor(client *Client) *commercialClientRuntime {
	if value, ok := commercialClientRuntimes.Load(client); ok {
		return value.(*commercialClientRuntime)
	}
	runtime := &commercialClientRuntime{}
	actual, _ := commercialClientRuntimes.LoadOrStore(client, runtime)
	return actual.(*commercialClientRuntime)
}

func (c *Client) commercialClock() func() time.Time {
	if c != nil && c.env != nil && c.env.Clock != nil {
		return c.env.Clock.Now
	}
	return time.Now
}

func (c *Client) commercialEnsureStoreLocked(ctx context.Context, runtime *commercialClientRuntime) (*commercialMongoStore, error) {
	if runtime.store != nil {
		return runtime.store, nil
	}
	if c == nil || c.env == nil {
		return nil, newGrowthError("growth database unavailable")
	}
	store, err := commercialOpenStore(ctx, c.env, c.commercialClock(), nil)
	if err != nil {
		return nil, err
	}
	runtime.store = store
	return store, nil
}

func (c *Client) commercialEnsureSyncLocked(ctx context.Context, runtime *commercialClientRuntime, startedAt time.Time, budget time.Duration) (*commercialSync, error) {
	if runtime.sync != nil {
		return runtime.sync, nil
	}
	cfg, err := ParseCommercialEnv(c.env.Vars)
	if err != nil {
		return nil, err
	}
	if cfg.Inert {
		return nil, newGrowthError("growth commercial is unconfigured")
	}
	store, err := c.commercialEnsureStoreLocked(ctx, runtime)
	if err != nil {
		return nil, err
	}
	ids, err := commercialNewIDs(cfg.HMACKey)
	if err != nil {
		return nil, err
	}
	var doer platform.Doer
	if c.env != nil {
		doer = c.env.HTTP
	}
	deliver, err := commercialNewDelivery(commercialDeliveryConfig{
		URL:         cfg.URL,
		BusinessKey: cfg.BusinessKey,
		TimeoutMs:   5_000,
		Doer:        doer,
	})
	if err != nil {
		return nil, err
	}
	var budgetMs *int64
	if ms := budget.Milliseconds(); ms > 0 {
		value := ms
		budgetMs = &value
	}
	syncState := newCommercialSync(commercialSyncDeps{
		Sources:   store.sources(),
		Directory: store,
		Store:     store,
		Deliver:   deliver,
		IDs:       ids,
	}, commercialSyncOptions{
		StartedAt: startedAt,
		BudgetMs:  budgetMs,
		Now:       c.commercialClock(),
		Warn: func(message string, fields map[string]any) {
			c.growthLogWarn(context.Background(), "[growth] "+message, fields)
		},
	})
	runtime.sync = syncState
	return syncState, nil
}

// SyncCommercial runs one bounded, durable commercial projection pass. It
// shares the process's first-run cutoff, cursors, resolved-row memory and
// failure counters across passes, like createCommercialSync in the TS worker.
func (c *Client) SyncCommercial(ctx context.Context, startedAt time.Time, budget time.Duration) (platform.GrowthCommercial, error) {
	if c == nil || c.env == nil {
		return platform.GrowthCommercial{}, newGrowthError("growth database unavailable")
	}
	cfg, err := ParseCommercialEnv(c.env.Vars)
	if err != nil {
		return platform.GrowthCommercial{}, err
	}
	if cfg.Inert {
		return platform.GrowthCommercial{}, nil
	}
	runtime := commercialRuntimeFor(c)
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	syncState, err := c.commercialEnsureSyncLocked(ctx, runtime, startedAt, budget)
	if err != nil {
		return platform.GrowthCommercial{}, err
	}
	report, err := syncState.pass(ctx)
	if err != nil {
		return platform.GrowthCommercial{}, err
	}
	return platform.GrowthCommercial{
		Sent:                report.Sent,
		Deduplicated:        report.Deduplicated,
		Rejected:            report.Rejected,
		Halted:              report.Halted,
		Failed:              report.Failed,
		More:                report.More,
		ConsecutiveFailures: int(syncState.consecutiveFailures()),
	}, nil
}

// CommercialHealth reports the commercial projection backlog and durable state
// counters. It never opens or invents a synthetic pass state.
func (c *Client) CommercialHealth(ctx context.Context) (map[string]any, error) {
	if c == nil || c.env == nil {
		return nil, newGrowthError("growth database unavailable")
	}
	cfg, err := ParseCommercialEnv(c.env.Vars)
	if err != nil {
		return nil, err
	}
	if cfg.Inert {
		return map[string]any{
			"polar_backlog": nil, "usage_backlog": nil,
			"accepted": int64(0), "rejected": int64(0), "unowned": int64(0),
			"vetoed": int64(0), "invalid": int64(0), "failures": int64(0),
			"halted": false, "seen_rows": int64(0),
		}, nil
	}
	runtime := commercialRuntimeFor(c)
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	store, err := c.commercialEnsureStoreLocked(ctx, runtime)
	if err != nil {
		return nil, err
	}
	health, err := store.Health(ctx)
	if err != nil {
		return nil, err
	}
	var backlog map[string]int64
	seenRows := 0
	if runtime.sync != nil {
		backlog, err = runtime.sync.backlog(ctx, commercialDefaultBacklogCap)
		if err != nil {
			return nil, err
		}
		seenRows = runtime.sync.seenSize()
	}
	result := map[string]any{
		"polar_backlog": nil,
		"usage_backlog": nil,
		"accepted":      health.Accepted,
		"rejected":      health.Rejected,
		"unowned":       health.Unowned,
		"vetoed":        health.Vetoed,
		"invalid":       health.Invalid,
		"failures":      health.Failures,
		"halted":        health.Halted,
		"seen_rows":     int64(seenRows),
	}
	if value, ok := backlog[commercialSourcePolar]; ok {
		result["polar_backlog"] = value
	}
	if value, ok := backlog[commercialSourceUsage]; ok {
		result["usage_backlog"] = value
	}
	return result, nil
}
