package usage

import (
	"context"
	"fmt"
	"time"
)

// SyncAiUsageBackfillJob mirrors syncAiUsageBackfillJob.
func SyncAiUsageBackfillJob(
	ctx context.Context,
	job AiUsageBackfillJob,
	store LedgerStore,
	cache Cache,
	listEvents PolarUsageEventsList,
	creditSourceReads CreditSourceReads,
	options BackfillSyncOptions,
	nowTime ...time.Time,
) (AiUsageBackfillResult, error) {
	now := time.Now().UTC()
	if len(nowTime) > 0 {
		now = nowTime[0]
	}
	options = BackfillSyncOptionsWithDefaults(options)
	requestedStart, ok := parseDateValue(job.CoverageStart)
	if !ok {
		return AiUsageBackfillResult{}, fmt.Errorf("invalid backfill coverageStart %q", job.CoverageStart)
	}
	retentionDays := GetAiUsageRetentionDays(string(job.PlanTier))
	retentionFloor := now.Add(-time.Duration(retentionDays) * 24 * time.Hour)
	coverageStart := requestedStart
	if retentionFloor.After(coverageStart) {
		coverageStart = retentionFloor
	}
	state, err := GetAiUsageLedgerState(ctx, store, job.ChannelID, job.CustomerID)
	if err != nil {
		return AiUsageBackfillResult{}, err
	}
	needsReportUpgrade := state == nil || state.ReportVersion < AIUsageReportVersion
	needsEarlierCoverage := needsReportUpgrade || state == nil || state.CoverageStart.After(coverageStart)
	freshness := time.Duration(options.FreshnessMS) * time.Millisecond
	if job.Reason == "api_request" {
		freshness = 60 * time.Second
	}
	isFresh := state != nil && now.Sub(state.BackfilledAt) < freshness
	if !needsEarlierCoverage && isFresh {
		return AiUsageBackfillResult{
			Status: "fresh", ChannelID: job.ChannelID,
			CoverageStart: isoMillis(state.CoverageStart), FetchedFrom: nil, TransactionCount: 0,
		}, nil
	}
	var overlapStart time.Time
	if state != nil {
		candidate := state.BackfilledAt.Add(-time.Duration(options.OverlapDays) * 24 * time.Hour)
		if retentionFloor.After(candidate) {
			overlapStart = retentionFloor
		} else {
			overlapStart = candidate
		}
	} else {
		overlapStart = coverageStart
	}
	fetchStart := overlapStart
	if needsEarlierCoverage && coverageStart.Before(overlapStart) {
		fetchStart = coverageStart
	}
	window := AiUsageWindow{
		From: fetchStart.UTC().Format("2006-01-02"), To: now.UTC().Format("2006-01-02"),
		TimeZone: "UTC", StartTimestamp: fetchStart, EndTimestampExclusive: now, Days: []string{},
	}
	transactions, err := FetchAiUsageTransactions(ctx, job.CustomerID, window, listEvents, creditSourceReads)
	if err != nil {
		return AiUsageBackfillResult{}, err
	}
	err = BackfillAiUsageLedger(ctx, store, cache, BackfillLedgerInput{
		ChannelID: job.ChannelID, CustomerID: job.CustomerID, PlanTier: job.PlanTier,
		CoverageStart: coverageStart, RebuildStart: &fetchStart, Transactions: transactions, Now: &now,
	})
	if err != nil {
		return AiUsageBackfillResult{}, err
	}
	if cache != nil {
		if _, err := cache.Incr(ctx, "twitch:"+job.ChannelID+":ai:usage-receipts:generation"); err != nil {
			return AiUsageBackfillResult{}, err
		}
	}
	fetchedFrom := isoMillis(fetchStart)
	return AiUsageBackfillResult{
		Status: "synced", ChannelID: job.ChannelID,
		CoverageStart: isoMillis(coverageStart), FetchedFrom: &fetchedFrom,
		TransactionCount: len(transactions),
	}, nil
}
