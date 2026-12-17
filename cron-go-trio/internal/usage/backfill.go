package usage

import (
	"context"
	"math"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
)

// BackfillConfig is the sync tuning of ai_usage_backfill.ts.
type BackfillConfig struct {
	OverlapDays float64 // AI_USAGE_BACKFILL_OVERLAP_DAYS, at least 1 (default 2)
	FreshnessMS float64 // AI_USAGE_BACKFILL_FRESHNESS_MS, at least 60 000 (default one day)
}

// LoadBackfillConfig reads the sync tuning (NaN stays NaN, as in JavaScript).
func LoadBackfillConfig(vars core.Vars) BackfillConfig {
	return BackfillConfig{
		OverlapDays: max(1, EnvNumber(vars, "AI_USAGE_BACKFILL_OVERLAP_DAYS", 2)),
		FreshnessMS: max(60_000, EnvNumber(vars, "AI_USAGE_BACKFILL_FRESHNESS_MS", float64(dayMS))),
	}
}

// BackfillPlan is what one sync must fetch, or Fresh when it can skip.
type BackfillPlan struct {
	Fresh         bool
	CoverageStart time.Time
	FetchStart    time.Time
	Window        Window
}

// PlanBackfill is the pure part of syncAiUsageBackfillJob.
func PlanBackfill(job BackfillJob, state *LedgerState, cfg BackfillConfig, now time.Time) (BackfillPlan, error) {
	now = doc.JSTime(now)
	requestedStart, ok := ParseDate(job.CoverageStart)
	if !ok {
		return BackfillPlan{}, errInvalidTime
	}
	retentionFloor, err := addDays(now, -float64(RetentionDays(job.PlanTier)))
	if err != nil {
		return BackfillPlan{}, err
	}
	coverageStart := retentionFloor
	if requestedStart.After(retentionFloor) {
		coverageStart = requestedStart
	}
	needsEarlier := state == nil || state.ReportVersion < ReportVersion || state.CoverageStart.After(coverageStart)
	freshness := cfg.FreshnessMS
	if job.Reason == ReasonAPIRequest {
		freshness = 60_000
	}
	if !needsEarlier && float64(now.Sub(state.BackfilledAt).Milliseconds()) < freshness {
		return BackfillPlan{Fresh: true, CoverageStart: state.CoverageStart}, nil
	}
	overlapStart := coverageStart
	if state != nil {
		overlapMS := max(float64(retentionFloor.UnixMilli()), float64(state.BackfilledAt.UnixMilli())-cfg.OverlapDays*float64(dayMS))
		if !doc.IsFinite(overlapMS) || math.Abs(overlapMS) > maxTimeMS {
			return BackfillPlan{}, errInvalidTime
		}
		overlapStart = msTime(int64(overlapMS))
	}
	fetchStart := overlapStart
	if needsEarlier && coverageStart.Before(overlapStart) {
		fetchStart = coverageStart
	}
	return BackfillPlan{
		CoverageStart: coverageStart, FetchStart: fetchStart,
		Window: Window{From: dayLabel(fetchStart), To: dayLabel(now), TimeZone: "UTC", Start: fetchStart, End: now, Days: []string{}},
	}, nil
}

// HistorySource fetches Polar usage history for one customer.
type HistorySource interface {
	FetchTransactions(ctx context.Context, customerID string, window Window) ([]Transaction, error)
}

// LedgerStore is the ledger side of a backfill sync.
type LedgerStore interface {
	State(ctx context.Context, channelID, customerID string) (*LedgerState, error)
	Backfill(ctx context.Context, in BackfillInput) error
}

// BackfillResult is AiUsageBackfillResult.
type BackfillResult struct {
	Status, ChannelID, CoverageStart string
	FetchedFrom                      *string
	TransactionCount                 int
}

// Fields are the result's log fields.
func (r BackfillResult) Fields() core.Fields {
	return core.Fields{"status": r.Status, "channelID": r.ChannelID, "coverageStart": r.CoverageStart, "fetchedFrom": ptrValue(r.FetchedFrom), "transactionCount": r.TransactionCount}
}

// SyncBackfillJob is syncAiUsageBackfillJob: refresh the ledger from Polar
// unless it is fresh, then bump the read-cache generation.
func SyncBackfillJob(ctx context.Context, job BackfillJob, ledger LedgerStore, history HistorySource, cache Cache, cfg BackfillConfig, now time.Time) (BackfillResult, error) {
	state, err := ledger.State(ctx, job.ChannelID, job.CustomerID)
	if err != nil {
		return BackfillResult{}, err
	}
	plan, err := PlanBackfill(job, state, cfg, now)
	if err != nil {
		return BackfillResult{}, err
	}
	if plan.Fresh {
		return BackfillResult{Status: "fresh", ChannelID: job.ChannelID, CoverageStart: ISO(plan.CoverageStart)}, nil
	}
	transactions, err := history.FetchTransactions(ctx, job.CustomerID, plan.Window)
	if err != nil {
		return BackfillResult{}, err
	}
	if err := ledger.Backfill(ctx, BackfillInput{
		ChannelID: job.ChannelID, CustomerID: job.CustomerID, PlanTier: job.PlanTier,
		CoverageStart: plan.CoverageStart, RebuildStart: plan.FetchStart, Transactions: transactions, Now: doc.JSTime(now),
	}); err != nil {
		return BackfillResult{}, err
	}
	if err := BumpGeneration(ctx, cache, job.ChannelID); err != nil {
		return BackfillResult{}, err
	}
	return BackfillResult{
		Status: "synced", ChannelID: job.ChannelID, CoverageStart: ISO(plan.CoverageStart),
		FetchedFrom: strPtr(ISO(plan.FetchStart)), TransactionCount: len(transactions),
	}, nil
}
