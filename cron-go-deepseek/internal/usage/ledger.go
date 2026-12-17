package usage

import (
	"context"
	"encoding/json"
	"time"
)

// LedgerStore is the persistence boundary for ai_usage_receipts,
// ai_usage_dailies and ai_usage_ledger_states. MongoStore implements it.
type LedgerStore interface {
	MarkDashboardsDirty(ctx context.Context, channelID, customerID string) error
	UpsertReceipt(ctx context.Context, key ReceiptKey, doc ReceiptDocument) (bool, error)
	FillReceiptEnrichment(ctx context.Context, key ReceiptKey, doc ReceiptDocument, receiptSource *string) error
	RebuildDaily(ctx context.Context, channelID, customerID string, tier Tier, from, to, now time.Time) error
	BulkWriteBackfill(ctx context.Context, writes []BackfillWrite) error
	UpsertLedgerState(ctx context.Context, channelID, customerID string, coverageStart, backfilledAt time.Time, reportVersion int) error
	FindLedgerState(ctx context.Context, channelID, customerID string) (*LedgerState, error)
	LoadDailyTotalSpent(ctx context.Context, channelID, customerID, fromDate, toDate string, now time.Time) (float64, error)
	FindReceipts(ctx context.Context, query ReceiptQuery) ([]ReceiptDocument, error)
	AdjustRetention(ctx context.Context, channelIDs []string, tier Tier, days int, now time.Time) error
}

// GetAiUsageRetentionDays mirrors getAiUsageRetentionDays.
func GetAiUsageRetentionDays(planTier any) int {
	return RetentionDays[ValidTier(planTier)]
}

func expiryFor(occurredAt time.Time, tier Tier) time.Time {
	return occurredAt.Add(time.Duration(GetAiUsageRetentionDays(string(tier))) * 24 * time.Hour)
}

// BuildQueuedReceiptInput mirrors buildQueuedAiUsageReceipt input.
type BuildQueuedReceiptInput struct {
	ChannelID  string
	CustomerID string
	OccurredAt *time.Time
	Context    AiUsageContext
	Credits    float64
	CostUSD    *float64
}

func receiptExtrasFromContext(ctx AiUsageContext, costUSD *float64) (actorID, actorLogin, actorName, voice *string, cost *float64, receiptSource *string) {
	if ctx.Receipt != nil {
		var idValue, loginValue, nameValue any
		if ctx.Receipt.Actor != nil {
			if ctx.Receipt.Actor.ID != nil {
				idValue = *ctx.Receipt.Actor.ID
			}
			if ctx.Receipt.Actor.Login != nil {
				loginValue = *ctx.Receipt.Actor.Login
			}
			if ctx.Receipt.Actor.Name != nil {
				nameValue = *ctx.Receipt.Actor.Name
			}
		}
		actorID, actorLogin, actorName = sanitizeActorFields(idValue, loginValue, nameValue)
		if ctx.Receipt.Voice != nil {
			voice = nullableString(*ctx.Receipt.Voice)
		}
		if ctx.Receipt.Source != nil {
			receiptSource = nullableString(*ctx.Receipt.Source)
		}
	}
	if costUSD != nil {
		cost = costUsdValue(*costUSD)
	}
	return
}

// BuildQueuedAiUsageReceipt mirrors buildQueuedAiUsageReceipt.
func BuildQueuedAiUsageReceipt(input BuildQueuedReceiptInput) *QueuedAiUsageReceipt {
	occurredAt := time.Now().UTC().Truncate(time.Millisecond)
	if input.OccurredAt != nil {
		occurredAt = input.OccurredAt.UTC().Truncate(time.Millisecond)
	}
	if input.ChannelID == "" || input.CustomerID == "" {
		return nil
	}
	credits := finiteNumber(input.Credits)
	if credits == nil {
		return nil
	}
	ctx := input.Context
	var adjustmentType *string
	sourceValue := any(ctx.Source)
	adjustmentType = ClassifyAdjustment(AdjustmentInput{
		EntryKind: ctx.EntryKind, Operation: ctx.Operation, Source: sourceValue,
	})
	var requestID *string
	if ctx.RequestID != "" {
		requestID = strPtr(ctx.RequestID)
	}
	source := nullableString(ctx.Source)
	if ctx.Receipt != nil && ctx.Receipt.Source != nil {
		if override := nullableString(*ctx.Receipt.Source); override != nil {
			source = override
		}
	}
	var model *string
	if ctx.Model != nil && *ctx.Model != "" {
		model = nullableString(*ctx.Model)
	} else if ctx.Receipt != nil && ctx.Receipt.Model != nil {
		model = nullableString(*ctx.Receipt.Model)
	}
	actorID, actorLogin, actorName, voice, cost, receiptSource := receiptExtrasFromContext(ctx, input.CostUSD)
	category := safeCategory(ctx.Category)
	receipt := &QueuedAiUsageReceipt{
		ChannelID: input.ChannelID, CustomerID: input.CustomerID,
		ID: ctx.EntryID, RequestID: requestID, OccurredAt: isoMillis(occurredAt),
		EntryKind: ctx.EntryKind, Category: category, Operation: ctx.Operation,
		Source: source, AdjustmentType: adjustmentType, Provider: ctx.Provider,
		Model: model, Quantity: ctx.Quantity, Unit: ctx.Unit, Credits: *credits,
		ResourceType: ctx.ResourceType, ResourceID: ctx.ResourceID, Itemized: true,
		ActorID: actorID, ActorLogin: actorLogin, ActorName: actorName,
		Voice: voice, CostUSD: cost, ReceiptSource: receiptSource,
	}
	return receipt
}

// EnqueueAiUsageReceipt mirrors enqueueAiUsageReceipt.
func EnqueueAiUsageReceipt(ctx context.Context, cache Cache, receipt *QueuedAiUsageReceipt, now ...time.Time) error {
	if receipt == nil {
		return nil
	}
	timestamp := time.Now().UTC()
	if len(now) > 0 {
		timestamp = now[0]
	}
	enqueuedAt := isoMillis(timestamp)
	copyReceipt := *receipt
	copyReceipt.EnqueuedAt = &enqueuedAt
	payload, err := marshalJSON(copyReceipt)
	if err != nil {
		return err
	}
	return cache.RPush(ctx, AIUsageReceiptQueueKey, string(payload))
}

func itemizedValue(value any) bool {
	result, ok := value.(bool)
	return ok && result
}

func jsPrimitiveString(value any) (string, bool) {
	switch v := value.(type) {
	case nil:
		return "", false
	case string:
		return v, v != ""
	case float64:
		if v == 0 || v != v {
			return "", false
		}
		return itoa64(int64(v)), true
	case bool:
		if !v {
			return "", false
		}
		return "true", true
	default:
		return "", false
	}
}

// ParseQueuedAiUsageReceipt mirrors parseQueuedAiUsageReceipt.
func ParseQueuedAiUsageReceipt(raw string) *QueuedAiUsageReceipt {
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil
	}
	occurredAt, occurredOK := parseDateValue(parsed["occurredAt"])
	credits := finiteNumber(parsed["credits"])
	channelID, channelOK := jsPrimitiveString(parsed["channelID"])
	customerID, customerOK := jsPrimitiveString(parsed["customerId"])
	id, idOK := jsPrimitiveString(parsed["id"])
	if !channelOK || !customerOK || !idOK || !occurredOK || credits == nil {
		return nil
	}
	entryKind := "usage"
	if kind, ok := parsed["entryKind"].(string); (ok && kind == "adjustment") || *credits < 0 {
		entryKind = "adjustment"
	}
	adjustment := ClassifyAdjustment(AdjustmentInput{
		EntryKind: entryKind, Operation: parsed["operation"], Source: parsed["source"],
		AdjustmentType: parsed["adjustmentType"],
	})
	operation := nullableString(parsed["operation"])
	if operation == nil {
		operation = strPtr("usage")
	}
	provider := nullableString(parsed["provider"])
	if provider == nil {
		provider = strPtr("unknown")
	}
	unit := exactUnit(parsed["unit"])
	resourceType := exactResourceType(parsed["resourceType"])
	actorID, actorLogin, actorName := sanitizeActorFields(parsed["actorId"], parsed["actorLogin"], parsed["actorName"])
	var cost *float64
	if rawCost, ok := parsed["costUsd"]; ok {
		cost = costUsdValue(rawCost)
	}
	return &QueuedAiUsageReceipt{
		ChannelID: channelID, CustomerID: customerID, ID: id,
		RequestID: nullableString(parsed["requestId"]), OccurredAt: isoMillis(occurredAt),
		EntryKind: entryKind, Category: safeCategory(parsed["category"]),
		Operation: *operation, Source: nullableString(parsed["source"]),
		AdjustmentType: adjustment, Provider: *provider,
		Model: nullableString(parsed["model"]), Quantity: finiteNumber(parsed["quantity"]),
		Unit: unit, Credits: *credits, ResourceType: resourceType,
		ResourceID: nullableString(parsed["resourceId"]), Itemized: itemizedValue(parsed["itemized"]),
		ActorID: actorID, ActorLogin: actorLogin, ActorName: actorName,
		Voice: nullableString(parsed["voice"]), CostUSD: cost,
		ReceiptSource: nullableString(parsed["receiptSource"]),
	}
}

// BuildReceiptDocument mirrors receiptDocument in ai_usage_ledger.ts.
func BuildReceiptDocument(receipt QueuedAiUsageReceipt, planTier any, now time.Time) ReceiptDocument {
	tier := ValidTier(planTier)
	occurredAt, ok := parseDateValue(receipt.OccurredAt)
	if !ok {
		occurredAt = time.Time{}
	}
	adjustment := receipt.AdjustmentType
	if adjustment == nil {
		adjustment = classifyAdjustmentForReceipt(receipt)
	}
	var source *string
	if receipt.Source != nil && *receipt.Source != "" {
		value := *receipt.Source
		source = &value
	}
	var adjustmentCopy *string
	if adjustment != nil {
		value := *adjustment
		adjustmentCopy = &value
	}
	doc := ReceiptDocument{
		ChannelID: receipt.ChannelID, CustomerID: receipt.CustomerID, EntryID: receipt.ID,
		RequestID: receipt.RequestID, OccurredAt: occurredAt, EntryKind: receipt.EntryKind,
		Category: safeCategory(receipt.Category), Operation: receipt.Operation,
		Source: source, AdjustmentType: adjustmentCopy, Provider: receipt.Provider,
		Model: receipt.Model, Quantity: receipt.Quantity, Unit: receipt.Unit,
		Credits: receipt.Credits, ResourceType: receipt.ResourceType,
		ResourceID: receipt.ResourceID, ActorID: receipt.ActorID,
		ActorLogin: receipt.ActorLogin, ActorName: receipt.ActorName,
		CostUSD: receipt.CostUSD, Voice: receipt.Voice, Itemized: receipt.Itemized,
		RetentionTier: tier, ExpiresAt: expiryFor(occurredAt, tier),
		CreatedAt: now.UTC().Truncate(time.Millisecond), UpdatedAt: now.UTC().Truncate(time.Millisecond),
	}
	return doc
}

// PersistAiUsageReceipt mirrors persistAiUsageReceipt. Returned result is
// "inserted", "duplicate" or "expired".
func PersistAiUsageReceipt(ctx context.Context, store LedgerStore, cache Cache, receipt QueuedAiUsageReceipt, planTier any, nowFunc func() time.Time) (string, error) {
	if nowFunc == nil {
		nowFunc = func() time.Time { return time.Now().UTC() }
	}
	result := ""
	err := WithAiUsageLock(ctx, cache, receipt.ChannelID, receipt.CustomerID, func(lockCtx context.Context) error {
		now := nowFunc()
		tier := ValidTier(planTier)
		if err := store.MarkDashboardsDirty(lockCtx, receipt.ChannelID, receipt.CustomerID); err != nil {
			return err
		}
		document := BuildReceiptDocument(receipt, tier, now)
		if !document.ExpiresAt.After(now) {
			result = "expired"
			return nil
		}
		key := ReceiptKey{ChannelID: receipt.ChannelID, CustomerID: receipt.CustomerID, EntryID: receipt.ID}
		upserted, err := store.UpsertReceipt(lockCtx, key, document)
		if err != nil {
			return err
		}
		if !upserted {
			if err := store.FillReceiptEnrichment(lockCtx, key, document, receipt.ReceiptSourceOf()); err != nil {
				return err
			}
		}
		occurredAt := document.OccurredAt.UTC()
		dayStart := time.Date(occurredAt.Year(), occurredAt.Month(), occurredAt.Day(), 0, 0, 0, 0, time.UTC)
		dayEnd := dayStart.Add(24*time.Hour - time.Millisecond)
		if err := store.RebuildDaily(lockCtx, receipt.ChannelID, receipt.CustomerID, tier, dayStart, dayEnd, now); err != nil {
			return err
		}
		if upserted {
			result = "inserted"
		} else {
			result = "duplicate"
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return result, nil
}

// BackfillLedgerInput mirrors backfillAiUsageLedger input.
type BackfillLedgerInput struct {
	ChannelID     string
	CustomerID    string
	PlanTier      any
	CoverageStart time.Time
	RebuildStart  *time.Time
	Transactions  []AiUsageTransaction
	Now           *time.Time
}

func receiptDocumentFromTransaction(transaction AiUsageTransaction, channelID, customerID string, tier Tier, now time.Time) ReceiptDocument {
	occurredAt, ok := parseDateValue(transaction.OccurredAt)
	if !ok {
		occurredAt = time.Time{}
	}
	adjustment := transaction.AdjustmentType
	if adjustment == nil {
		adjustment = ClassifyAdjustment(AdjustmentInput{
			EntryKind: transaction.EntryKind, Operation: transaction.Operation,
			Source: derefString(transaction.Source),
		})
	}
	var adjustmentCopy *string
	if adjustment != nil {
		value := *adjustment
		adjustmentCopy = &value
	}
	var source *string
	if transaction.Source != nil && *transaction.Source != "" {
		value := *transaction.Source
		source = &value
	}
	operation := transaction.Operation
	if operation == "" {
		operation = "usage"
	}
	return ReceiptDocument{
		ChannelID: channelID, CustomerID: customerID, EntryID: transaction.ID,
		RequestID: transaction.RequestID, OccurredAt: occurredAt, EntryKind: transaction.EntryKind,
		Category: safeCategory(transaction.Category), Operation: operation,
		Source: source, AdjustmentType: adjustmentCopy, Provider: transaction.Provider,
		Model: transaction.Model, Quantity: transaction.Quantity, Unit: transaction.Unit,
		Credits: transaction.Credits, ResourceType: transaction.ResourceType,
		ResourceID: transaction.ResourceID, ActorID: transaction.ActorID,
		ActorLogin: transaction.ActorLogin, ActorName: transaction.ActorName,
		CostUSD: transaction.CostUSD, Voice: transaction.Voice, Itemized: transaction.Itemized,
		RetentionTier: tier, ExpiresAt: expiryFor(occurredAt, tier),
		CreatedAt: now.UTC().Truncate(time.Millisecond), UpdatedAt: now.UTC().Truncate(time.Millisecond),
	}
}

// BackfillAiUsageLedger mirrors backfillAiUsageLedger.
func BackfillAiUsageLedger(ctx context.Context, store LedgerStore, cache Cache, input BackfillLedgerInput) error {
	return WithAiUsageLock(ctx, cache, input.ChannelID, input.CustomerID, func(lockCtx context.Context) error {
		if err := store.MarkDashboardsDirty(lockCtx, input.ChannelID, input.CustomerID); err != nil {
			return err
		}
		tier := ValidTier(input.PlanTier)
		now := time.Now().UTC()
		if input.Now != nil {
			now = *input.Now
		}
		floor := now.Add(-time.Duration(GetAiUsageRetentionDays(string(tier))) * 24 * time.Hour)
		receipts := make([]ReceiptDocument, 0, len(input.Transactions))
		for _, transaction := range input.Transactions {
			occurredAt, ok := parseDateValue(transaction.OccurredAt)
			if !ok || occurredAt.Before(floor) {
				continue
			}
			receipts = append(receipts, receiptDocumentFromTransaction(transaction, input.ChannelID, input.CustomerID, tier, now))
		}
		for offset := 0; offset < len(receipts); offset += 500 {
			end := offset + 500
			if end > len(receipts) {
				end = len(receipts)
			}
			batch := receipts[offset:end]
			if len(batch) == 0 {
				continue
			}
			writes := make([]BackfillWrite, 0, len(batch))
			for _, document := range batch {
				key := ReceiptKey{ChannelID: input.ChannelID, CustomerID: input.CustomerID, EntryID: document.EntryID}
				var documentSource *string
				if document.Source != nil && *document.Source != "" {
					value := *document.Source
					documentSource = &value
				}
				writes = append(writes, BackfillWrite{
					ChannelID: input.ChannelID, CustomerID: input.CustomerID, Key: key,
					Document: document, Source: documentSource, AdjustmentType: document.AdjustmentType,
				})
			}
			if err := store.BulkWriteBackfill(lockCtx, writes); err != nil {
				return err
			}
		}
		rebuildStart := input.CoverageStart
		if input.RebuildStart != nil {
			rebuildStart = *input.RebuildStart
		}
		if err := store.RebuildDaily(lockCtx, input.ChannelID, input.CustomerID, tier, rebuildStart, now, now); err != nil {
			return err
		}
		return store.UpsertLedgerState(lockCtx, input.ChannelID, input.CustomerID, input.CoverageStart, now, AIUsageReportVersion)
	})
}

// GetAiUsageLedgerState mirrors getAiUsageLedgerState.
func GetAiUsageLedgerState(ctx context.Context, store LedgerStore, channelID, customerID string) (*LedgerState, error) {
	return store.FindLedgerState(ctx, channelID, customerID)
}

// HasAiUsageLedgerCoverage mirrors hasAiUsageLedgerCoverage.
func HasAiUsageLedgerCoverage(ctx context.Context, store LedgerStore, channelID, customerID string, startsAt time.Time) (bool, error) {
	state, err := store.FindLedgerState(ctx, channelID, customerID)
	if err != nil {
		return false, err
	}
	if state == nil {
		return false, nil
	}
	return !state.CoverageStart.After(startsAt) && state.ReportVersion >= AIUsageReportVersion, nil
}

// GetAiUsageLedgerStatus mirrors getAiUsageLedgerStatus.
func GetAiUsageLedgerStatus(ctx context.Context, store LedgerStore, channelID, customerID string, startsAt time.Time) (AiUsageLedgerStatus, error) {
	state, err := store.FindLedgerState(ctx, channelID, customerID)
	if err != nil {
		return AiUsageLedgerStatus{}, err
	}
	ready := state != nil && !state.CoverageStart.After(startsAt) && state.ReportVersion >= AIUsageReportVersion
	status := "pending"
	if ready {
		status = "ready"
	}
	requested := isoMillis(startsAt)
	result := AiUsageLedgerStatus{Status: status, RequestedCoverageStart: requested}
	if state != nil {
		coverage := isoMillis(state.CoverageStart)
		synced := isoMillis(state.BackfilledAt)
		result.CoverageStart = &coverage
		result.LastSyncedAt = &synced
	}
	return result, nil
}

// LoadPacingHistoryInput mirrors loadAiUsagePacingHistory input.
type LoadPacingHistoryInput struct {
	ChannelID        string
	CustomerID       string
	PlanTier         any
	AccountCreatedAt *time.Time
	Now              *time.Time
}

// LoadAiUsagePacingHistory mirrors loadAiUsagePacingHistory.
func LoadAiUsagePacingHistory(ctx context.Context, store LedgerStore, input LoadPacingHistoryInput) (*AiUsagePacingHistory, error) {
	now := time.Now().UTC()
	if input.Now != nil {
		now = *input.Now
	}
	retentionDays := GetAiUsageRetentionDays(input.PlanTier)
	retentionStart := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	retentionStart = retentionStart.AddDate(0, 0, -(retentionDays - 1))
	var accountCreatedAt *time.Time
	if input.AccountCreatedAt != nil && !input.AccountCreatedAt.IsZero() {
		value := input.AccountCreatedAt.UTC()
		accountCreatedAt = &value
	}
	historyStart := retentionStart
	if accountCreatedAt != nil && accountCreatedAt.After(retentionStart) {
		historyStart = *accountCreatedAt
	}
	state, err := GetAiUsageLedgerState(ctx, store, input.ChannelID, input.CustomerID)
	if err != nil {
		return nil, err
	}
	if state == nil || state.CoverageStart.After(historyStart) {
		return nil, nil
	}
	from := historyStart.UTC().Format("2006-01-02")
	to := now.UTC().Format("2006-01-02")
	totalSpentCredits, err := store.LoadDailyTotalSpent(ctx, input.ChannelID, input.CustomerID, from, to, now)
	if err != nil {
		return nil, err
	}
	if totalSpentCredits < 0 {
		totalSpentCredits = 0
	}
	elapsedDays := (float64(now.Sub(historyStart)) / float64(time.Millisecond)) / millisecondsPerDay
	if elapsedDays < 1 {
		elapsedDays = 1
	}
	dayCount := float64(retentionDays)
	if elapsedDays < dayCount {
		dayCount = elapsedDays
	}
	return &AiUsagePacingHistory{
		AverageDailyCredits: totalSpentCredits / dayCount,
		TotalSpentCredits:   totalSpentCredits,
		DayCount:            dayCount,
		From:                from,
		To:                  to,
	}, nil
}

// LoadAiUsageLedgerTransactions mirrors loadAiUsageLedgerTransactions.
func LoadAiUsageLedgerTransactions(ctx context.Context, store LedgerStore, query ReceiptQuery) ([]AiUsageTransaction, error) {
	documents, err := store.FindReceipts(ctx, query)
	if err != nil {
		return nil, err
	}
	transactions := make([]AiUsageTransaction, 0, len(documents))
	for _, document := range documents {
		var source *string
		if document.Source != nil && *document.Source != "" {
			value := *document.Source
			source = &value
		}
		adjustment := document.AdjustmentType
		if adjustment == nil || *adjustment == "" {
			adjustment = classifyAdjustmentForDocument(document)
		}
		var adjustmentCopy *string
		if adjustment != nil {
			value := *adjustment
			adjustmentCopy = &value
		}
		transaction := AiUsageTransaction{
			ID: document.EntryID, RequestID: document.RequestID,
			OccurredAt: isoMillis(document.OccurredAt), EntryKind: document.EntryKind,
			Category: safeCategory(document.Category), Operation: document.Operation,
			Source: source, AdjustmentType: adjustmentCopy, Provider: document.Provider,
			Model: document.Model, Quantity: document.Quantity, Unit: document.Unit,
			Credits: document.Credits, ResourceType: document.ResourceType,
			ResourceID: document.ResourceID, Itemized: document.Itemized,
			ActorID: document.ActorID, ActorLogin: document.ActorLogin, ActorName: document.ActorName,
			Voice: document.Voice,
		}
		if query.IncludeCostUSD {
			transaction.CostUSD = document.CostUSD
		}
		transactions = append(transactions, transaction)
	}
	return transactions, nil
}

// AdjustAiUsageRetention mirrors adjustAiUsageRetention.
func AdjustAiUsageRetention(ctx context.Context, store LedgerStore, channelIDs []string, planTier any, now time.Time) error {
	if len(channelIDs) == 0 {
		return nil
	}
	tier := ValidTier(planTier)
	days := GetAiUsageRetentionDays(string(tier))
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return store.AdjustRetention(ctx, channelIDs, tier, days, now)
}

// normalizeUtcDay returns the UTC day start and day end (23:59:59.999).
func normalizeUtcDayRange(from, to time.Time) (time.Time, time.Time) {
	fromUTC := from.UTC()
	fromStart := time.Date(fromUTC.Year(), fromUTC.Month(), fromUTC.Day(), 0, 0, 0, 0, time.UTC)
	toUTC := to.UTC()
	toStart := time.Date(toUTC.Year(), toUTC.Month(), toUTC.Day(), 0, 0, 0, 0, time.UTC)
	return fromStart, toStart.Add(24*time.Hour - time.Millisecond)
}
