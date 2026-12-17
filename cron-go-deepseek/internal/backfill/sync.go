package backfill

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/usage"
)

// PolarHistory is the read-only Polar reporting surface used by the backfill:
// usage events, meter credits, benefit grants and orders via GET requests.
// Billing writes stay with platform.Polar and are never used here.
type PolarHistory struct {
	Client *usage.PolarHTTP
}

// NewPolarHistory builds the read-only Polar history client over the shared
// platform HTTP doer and environment variables.
func NewPolarHistory(doer platform.Doer, vars platform.Vars) *PolarHistory {
	return &PolarHistory{Client: usage.NewPolarHTTP(doer, vars)}
}

// Sync refreshes one channel/customer ledger from Polar history and persists
// the receipts, daily aggregates and ledger coverage state.
func (h *PolarHistory) Sync(
	ctx context.Context,
	store usage.LedgerStore,
	cache usage.Cache,
	job usage.AiUsageBackfillJob,
	options usage.BackfillSyncOptions,
	now time.Time,
) (usage.AiUsageBackfillResult, error) {
	if h == nil || h.Client == nil {
		return usage.AiUsageBackfillResult{}, errors.New("Polar usage history client is unavailable")
	}
	list := usage.PolarUsageEventsList(h.Client.ListUsageEvents)
	reads := usage.NewPolarCreditReads(job.CustomerID, h.Client)
	return syncWith(ctx, store, cache, job, options, now, list, reads)
}

func syncWith(
	ctx context.Context,
	store usage.LedgerStore,
	cache usage.Cache,
	job usage.AiUsageBackfillJob,
	options usage.BackfillSyncOptions,
	now time.Time,
	list usage.PolarUsageEventsList,
	reads usage.CreditSourceReads,
) (usage.AiUsageBackfillResult, error) {
	if list == nil {
		return usage.AiUsageBackfillResult{}, errors.New("Polar usage event lister is unavailable")
	}
	if reads == nil {
		return usage.AiUsageBackfillResult{}, errors.New("Polar credit source reader is unavailable")
	}
	return usage.SyncAiUsageBackfillJob(ctx, job, store, cache, list, reads, options, now)
}
