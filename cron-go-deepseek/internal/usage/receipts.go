package usage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

func nullish(m map[string]any, key string, fallbackKey string) any {
	if m == nil {
		return nil
	}
	if v, ok := m[key]; ok && v != nil {
		return v
	}
	if fallbackKey == "" {
		return nil
	}
	return m[fallbackKey]
}

// NormalizePolarUsageEvent mirrors normalizePolarUsageEvent. Only receipt-safe
// fields are copied; private event metadata never reaches a receipt.
func NormalizePolarUsageEvent(event AiUsageEvent) *AiUsageTransaction {
	if doc.String(event, "name") != "ai_usage" || doc.String(event, "source") != "user" {
		return nil
	}
	timestamp, ok := parseDateValue(doc.Get(event, "timestamp"))
	if !ok {
		return nil
	}
	metadata := doc.Map(event, "metadata")
	if metadata == nil {
		metadata = map[string]any{}
	}
	credits := finiteNumber(metadata["credits"])
	if credits == nil {
		return nil
	}
	schemaNumber := finiteNumber(metadata["schema_version"])
	itemized := schemaNumber != nil && *schemaNumber == 1
	entryID := ""
	if value := optionalSafeText(metadata["entry_id"], 128); value != nil {
		entryID = *value
	} else if value := optionalSafeText(doc.Get(event, "id"), 128); value != nil {
		entryID = *value
	} else {
		entryID = "usage-" + itoa64(timestamp.UnixMilli())
	}
	entryKind := "usage"
	if kind, ok := metadata["entry_kind"].(string); (ok && kind == "adjustment") || *credits < 0 {
		entryKind = "adjustment"
	}
	unit := exactUnit(metadata["unit"])
	resourceType := exactResourceType(metadata["resource_type"])
	var adjustmentType *string
	operationRaw := metadata["operation"]
	sourceRaw := metadata["usage_source"]
	reasonRaw := metadata["reason"]
	adjustmentType = ClassifyAdjustment(AdjustmentInput{
		EntryKind: entryKind, Operation: operationRaw, Source: sourceRaw, Reason: reasonRaw,
	})
	return &AiUsageTransaction{
		ID:             entryID,
		RequestID:      optionalSafeText(metadata["request_id"], 128),
		OccurredAt:     isoMillis(timestamp),
		EntryKind:      entryKind,
		Category:       receiptCategory(metadata["category"]),
		Operation:      safeText(operationRaw, "usage", 96),
		Source:         optionalSafeText(metadata["usage_source"], 128),
		AdjustmentType: adjustmentType,
		Provider:       safeText(metadata["provider"], "unknown", 96),
		Model:          optionalSafeText(metadata["model"], 128),
		Quantity:       finiteNumber(metadata["quantity"]),
		Unit:           unit,
		Credits:        *credits,
		ResourceType:   resourceType,
		ResourceID:     optionalSafeText(metadata["resource_id"], 128),
		Itemized:       itemized,
	}
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	var u int64
	if neg {
		u = -n
	} else {
		u = n
	}
	var buf [32]byte
	i := len(buf)
	for u > 0 {
		i--
		buf[i] = byte('0' + u%10)
		u /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// NormalizePolarCreditEvent mirrors normalizePolarCreditEvent. Reporting only:
// Polar already applied these credits, so this is never ingested as usage.
func NormalizePolarCreditEvent(event AiUsageEvent) *AiUsageTransaction {
	if doc.String(event, "name") != "meter.credited" || doc.String(event, "source") != "system" {
		return nil
	}
	id := optionalSafeText(doc.Get(event, "id"), 128)
	timestamp, ok := parseDateValue(doc.Get(event, "timestamp"))
	metadata := doc.Map(event, "metadata")
	if metadata == nil {
		metadata = map[string]any{}
	}
	if id == nil || !ok {
		return nil
	}
	meterValue := nullish(metadata, "meterId", "meter_id")
	if meterText, ok := meterValue.(string); !ok || meterText != AICreditsMeterID {
		return nil
	}
	unitsValue, unitsIsNumber := strictNumeric(metadata["units"])
	if !unitsIsNumber || unitsValue <= 0 {
		return nil
	}
	rollover, rolloverOK := metadata["rollover"].(bool)
	if !rolloverOK {
		return nil
	}
	operation := "period_credit_grant"
	if rollover {
		operation = "permanent_credit_grant"
	}
	negUnits := -unitsValue
	return &AiUsageTransaction{
		ID:             "polar-credit:" + *id,
		RequestID:      nil,
		OccurredAt:     isoMillis(timestamp),
		EntryKind:      "adjustment",
		Category:       CategoryCreditAdjustment,
		Operation:      operation,
		Source:         strPtr("polar_meter_credit"),
		AdjustmentType: strPtr("native_grant"),
		Provider:       "polar",
		Model:          nil,
		Quantity:       nil,
		Unit:           nil,
		Credits:        negUnits,
		ResourceType:   nil,
		ResourceID:     nil,
		Itemized:       true,
	}
}

func transactionOrder(left, right AiUsageTransaction) bool {
	if left.OccurredAt != right.OccurredAt {
		return left.OccurredAt > right.OccurredAt
	}
	return left.ID > right.ID
}

func exactUnit(value any) *string {
	s, ok := value.(string)
	if !ok {
		return nil
	}
	switch s {
	case "characters", "tokens", "minutes":
		return &s
	default:
		return nil
	}
}

func exactResourceType(value any) *string {
	s, ok := value.(string)
	if !ok {
		return nil
	}
	switch s {
	case "speech", "voice_preview", "llm_generation", "vod_analysis":
		return &s
	default:
		return nil
	}
}

// FetchAiUsageTransactions mirrors fetchAiUsageTransactions. Provider errors
// from listEvents propagate unchanged.
func FetchAiUsageTransactions(
	ctx context.Context,
	customerID string,
	window AiUsageWindow,
	listEvents PolarUsageEventsList,
	creditSourceReads CreditSourceReads,
) ([]AiUsageTransaction, error) {
	if listEvents == nil {
		return nil, errors.New("fetchAiUsageTransactions requires listEvents")
	}
	transactions := make(map[string]AiUsageTransaction)
	sourceEvents := make([]AiUsageEvent, 0)
	sourceEventSeen := make(map[string]bool)
	type stream struct {
		name      string
		source    string
		normalize func(AiUsageEvent) *AiUsageTransaction
	}
	streams := []stream{
		{name: "ai_usage", source: "user", normalize: NormalizePolarUsageEvent},
		{name: "meter.credited", source: "system", normalize: NormalizePolarCreditEvent},
		{name: "benefit.granted", source: "system", normalize: func(AiUsageEvent) *AiUsageTransaction { return nil }},
		{name: "benefit.cycled", source: "system", normalize: func(AiUsageEvent) *AiUsageTransaction { return nil }},
	}
	matchDelta := time.Duration(CreditSourceMatchMillis) * time.Millisecond
	for _, current := range streams {
		complete := false
		for page := 1; page <= AIUsageMaxPolarPages; page++ {
			startTimestamp := window.StartTimestamp
			endTimestamp := window.EndTimestampExclusive
			if current.source == "system" {
				startTimestamp = startTimestamp.Add(-matchDelta)
				endTimestamp = endTimestamp.Add(matchDelta)
			}
			result, err := listEvents(ctx, PolarEventsListRequest{
				CustomerID: customerID, Name: current.name, Source: current.source,
				StartTimestamp: startTimestamp, EndTimestamp: endTimestamp,
				Page: page, Limit: AIUsagePageSize, Sorting: []string{"-timestamp"},
			})
			if err != nil {
				return nil, err
			}
			items := result.Items
			if items == nil {
				items = []AiUsageEvent{}
			}
			for _, item := range items {
				if current.source == "system" {
					if eventID, ok := doc.Get(item, "id").(string); ok {
						if !sourceEventSeen[eventID] {
							sourceEventSeen[eventID] = true
						}
						// Keep the newest occurrence of a stable event id.
						replaced := false
						for i := range sourceEvents {
							if existingID, _ := doc.Get(sourceEvents[i], "id").(string); existingID == eventID {
								sourceEvents[i] = item
								replaced = true
								break
							}
						}
						if !replaced {
							sourceEvents = append(sourceEvents, item)
						}
					}
				}
				normalized := current.normalize(item)
				if normalized == nil {
					continue
				}
				occurredAt, ok := parseDateValue(normalized.OccurredAt)
				if !ok {
					continue
				}
				if !occurredAt.Before(window.StartTimestamp) && occurredAt.Before(window.EndTimestampExclusive) {
					transactions[normalized.ID] = *normalized
				}
			}
			pagination := result.Pagination
			hasAnother := false
			if pagination.MaxPage != nil {
				hasAnother = float64(page) < *pagination.MaxPage
			} else {
				hasAnother = (pagination.HasNextPage != nil && *pagination.HasNextPage) || len(items) == AIUsagePageSize
			}
			if !hasAnother {
				complete = true
				break
			}
		}
		if !complete {
			return nil, limitError("Usage history is too large for this date range")
		}
	}
	creditSources, err := ClassifyPolarCreditSources(ctx, customerID, sourceEvents, creditSourceReads)
	if err != nil {
		return nil, err
	}
	for eventID, adjustmentType := range creditSources {
		receipt, exists := transactions["polar-credit:"+eventID]
		if !exists {
			continue
		}
		value := adjustmentType
		receipt.AdjustmentType = &value
		transactions["polar-credit:"+eventID] = receipt
	}
	out := make([]AiUsageTransaction, 0, len(transactions))
	for _, transaction := range transactions {
		out = append(out, transaction)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return transactionOrder(out[i], out[j])
	})
	return out, nil
}

// BuildAiUsageSummary mirrors buildAiUsageSummary.
func BuildAiUsageSummary(transactions []AiUsageTransaction, window AiUsageWindow) AiUsageSummary {
	type dailyAccumulator struct {
		date             string
		credits          float64
		transactionCount float64
	}
	dailyOrder := make([]string, 0, len(window.Days))
	daily := make(map[string]*dailyAccumulator, len(window.Days))
	for _, date := range window.Days {
		if _, exists := daily[date]; !exists {
			dailyOrder = append(dailyOrder, date)
		}
		daily[date] = &dailyAccumulator{date: date}
	}
	type categoryAccumulator struct {
		category         AiUsageReceiptCategory
		credits          float64
		transactionCount float64
	}
	categories := make(map[AiUsageReceiptCategory]*categoryAccumulator)
	totalSpentCredits := 0.0
	grantedCredits := 0.0
	transactionCount := 0.0
	location, _, err := loadTimeZone(window.TimeZone)
	if err != nil {
		location = time.UTC
	}
	for _, transaction := range transactions {
		if transaction.Credits <= 0 || transaction.EntryKind == "adjustment" {
			if transaction.Credits < 0 {
				grantedCredits += -transaction.Credits
			}
			continue
		}
		totalSpentCredits += transaction.Credits
		transactionCount += 1
		occurredAt, ok := parseDateValue(transaction.OccurredAt)
		if !ok {
			continue
		}
		date := formatLocalDate(occurredAt, location)
		if day, exists := daily[date]; exists {
			day.credits += transaction.Credits
			day.transactionCount += 1
		}
		category := categories[transaction.Category]
		if category == nil {
			category = &categoryAccumulator{category: transaction.Category}
			categories[transaction.Category] = category
		}
		category.credits += transaction.Credits
		category.transactionCount += 1
	}
	categoryList := make([]*categoryAccumulator, 0, len(categories))
	for _, category := range categories {
		categoryList = append(categoryList, category)
	}
	sort.SliceStable(categoryList, func(i, j int) bool {
		if categoryList[i].credits != categoryList[j].credits {
			return categoryList[i].credits > categoryList[j].credits
		}
		return string(categoryList[i].category) < string(categoryList[j].category)
	})
	categoryRows := make([]SummaryCategory, 0, len(categoryList))
	for _, category := range categoryList {
		percentage := 0.0
		if totalSpentCredits > 0 {
			percentage = platform.RoundJS((category.credits/totalSpentCredits)*10_000) / 100
		}
		categoryRows = append(categoryRows, SummaryCategory{
			Category: category.category, Credits: category.credits,
			TransactionCount: category.transactionCount, Percentage: percentage,
		})
	}
	dailyRows := make([]SummaryDaily, 0, len(dailyOrder))
	for _, date := range dailyOrder {
		day := daily[date]
		dailyRows = append(dailyRows, SummaryDaily{
			Date: day.date, Credits: day.credits, TransactionCount: day.transactionCount,
		})
	}
	dayCount := len(window.Days)
	average := 0.0
	if dayCount > 0 {
		average = platform.RoundJS((totalSpentCredits/float64(dayCount))*100) / 100
	}
	return AiUsageSummary{
		SchemaVersion:            AIUsageReceiptSchemaVersion,
		ItemizationStartedAt:     AIUsageItemizationStartedAt,
		Period:                   SummaryPeriod{From: window.From, To: window.To, TimeZone: window.TimeZone, DayCount: dayCount},
		TotalSpentCredits:        totalSpentCredits,
		AverageDailySpentCredits: average,
		GrantedCredits:           grantedCredits,
		NetConsumedCredits:       totalSpentCredits - grantedCredits,
		TransactionCount:         transactionCount,
		Daily:                    dailyRows,
		Categories:               categoryRows,
	}
}

func encodeCursor(transaction AiUsageTransaction) (string, error) {
	payload, err := marshalJSON(struct {
		ID string `json:"id"`
		At string `json:"at"`
	}{ID: transaction.ID, At: transaction.OccurredAt})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(payload), nil
}

func decodeCursor(value string) (id, at string, err error) {
	raw, decodeErr := base64.RawURLEncoding.DecodeString(value)
	if decodeErr != nil {
		raw, decodeErr = base64.URLEncoding.DecodeString(value)
	}
	if decodeErr != nil {
		return "", "", validationError("Invalid transaction cursor")
	}
	var parsed struct {
		ID *string `json:"id"`
		At *string `json:"at"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.ID == nil || parsed.At == nil {
		return "", "", validationError("Invalid transaction cursor")
	}
	return *parsed.ID, *parsed.At, nil
}

// PaginateInput mirrors paginateAiUsageTransactions input.
type PaginateInput struct {
	Transactions []AiUsageTransaction
	Category     string
	Cursor       string
	Limit        *int
}

// PaginateResult mirrors paginateAiUsageTransactions result.
type PaginateResult struct {
	Items      []AiUsageTransaction
	NextCursor *string
}

// PaginateAiUsageTransactions mirrors paginateAiUsageTransactions.
func PaginateAiUsageTransactions(input PaginateInput) (PaginateResult, error) {
	category := wire.TrimSpace(input.Category)
	if category != "" && category != "uncategorized" && !receiptCategories[category] {
		return PaginateResult{}, validationError("Invalid usage category")
	}
	limit := 25
	if input.Limit != nil {
		limit = *input.Limit
	}
	if limit < 1 || limit > 100 {
		return PaginateResult{}, validationError("limit must be between 1 and 100")
	}
	filtered := make([]AiUsageTransaction, 0, len(input.Transactions))
	for _, transaction := range input.Transactions {
		if category == "" || string(transaction.Category) == category {
			filtered = append(filtered, transaction)
		}
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		return transactionOrder(filtered[i], filtered[j])
	})
	start := 0
	if input.Cursor != "" {
		cursorID, cursorAt, err := decodeCursor(input.Cursor)
		if err != nil {
			return PaginateResult{}, err
		}
		cursorIndex := -1
		for i := range filtered {
			if filtered[i].ID == cursorID && filtered[i].OccurredAt == cursorAt {
				cursorIndex = i
				break
			}
		}
		if cursorIndex < 0 {
			return PaginateResult{}, validationError("Transaction cursor is no longer available")
		}
		start = cursorIndex + 1
	}
	end := start + limit
	if end > len(filtered) {
		end = len(filtered)
	}
	if start > len(filtered) {
		start = len(filtered)
	}
	if end < start {
		end = start
	}
	items := append([]AiUsageTransaction{}, filtered[start:end]...)
	hasNext := start+len(items) < len(filtered)
	var nextCursor *string
	if hasNext && len(items) > 0 {
		encoded, err := encodeCursor(items[len(items)-1])
		if err != nil {
			return PaginateResult{}, err
		}
		nextCursor = &encoded
	}
	return PaginateResult{Items: items, NextCursor: nextCursor}, nil
}

// CachedTransactionsInput mirrors getCachedAiUsageTransactions input.
type CachedTransactionsInput struct {
	ChannelID  string
	CustomerID string
	Window     AiUsageWindow
	PlanTier   Tier
	Store      LedgerStore
	Cache      Cache
	Now        func() time.Time
}

func shortSHA256(value string, length int) string {
	encoded := wire.SHA256Hex([]byte(value))
	if length < len(encoded) {
		return encoded[:length]
	}
	return encoded
}

// GetCachedAiUsageTransactions mirrors getCachedAiUsageTransactions.
func GetCachedAiUsageTransactions(ctx context.Context, input CachedTransactionsInput) (AiUsageLedgerRead, error) {
	customerHash := shortSHA256(input.CustomerID, 16)
	timeZoneHash := shortSHA256(input.Window.TimeZone, 12)
	boundaryHash := shortSHA256(isoMillis(input.Window.StartTimestamp)+"|"+isoMillis(input.Window.EndTimestampExclusive), 12)
	cache := input.Cache
	generation := "0"
	cacheKey := func() string {
		return "twitch:" + input.ChannelID + ":ai:usage-receipts:v2:" + generation + ":" +
			customerHash + ":" + timeZoneHash + ":" + boundaryHash + ":" + input.Window.From + ":" + input.Window.To
	}
	if cache != nil {
		generationValue, found, err := cache.Get(ctx, "twitch:"+input.ChannelID+":ai:usage-receipts:generation")
		if err != nil {
			cache = nil
		} else {
			if found && generationValue != "" {
				generation = generationValue
			}
			cached, cachedFound, cacheErr := cache.Get(ctx, cacheKey())
			if cacheErr != nil {
				cache = nil
			} else if cachedFound && cached != "" {
				trimmed := strings.TrimSpace(cached)
				if strings.HasPrefix(trimmed, "[") {
					var transactions []AiUsageTransaction
					if err := json.Unmarshal([]byte(cached), &transactions); err != nil {
						cache = nil
					} else if transactions == nil {
						transactions = []AiUsageTransaction{}
					}
					if cache != nil {
						ledger, ledgerErr := GetAiUsageLedgerStatus(ctx, input.Store, input.ChannelID, input.CustomerID, input.Window.StartTimestamp)
						if ledgerErr != nil {
							cache = nil
						} else {
							if ledger.Status == "pending" {
								if _, enqueueErr := EnqueueAiUsageBackfill(ctx, cache, BackfillEnqueueInput{
									ChannelID: input.ChannelID, CustomerID: input.CustomerID,
									PlanTier: input.PlanTier, Reason: "api_request",
								}); enqueueErr != nil {
									cache = nil
								}
							}
							if cache != nil {
								return AiUsageLedgerRead{Transactions: transactions, Ledger: ledger}, nil
							}
						}
					}
				}
			}
		}
	}

	ledger, err := GetAiUsageLedgerStatus(ctx, input.Store, input.ChannelID, input.CustomerID, input.Window.StartTimestamp)
	if err != nil {
		return AiUsageLedgerRead{}, err
	}
	if ledger.Status == "pending" && cache != nil {
		if _, err := EnqueueAiUsageBackfill(ctx, cache, BackfillEnqueueInput{
			ChannelID: input.ChannelID, CustomerID: input.CustomerID,
			PlanTier: input.PlanTier, Reason: "api_request",
		}); err != nil {
			return AiUsageLedgerRead{}, err
		}
	}
	transactions, err := LoadAiUsageLedgerTransactions(ctx, input.Store, ReceiptQuery{
		ChannelID: input.ChannelID, CustomerID: input.CustomerID,
		StartTimestamp:        input.Window.StartTimestamp,
		EndTimestampExclusive: input.Window.EndTimestampExclusive,
		Now:                   time.Now().UTC(),
	})
	if err != nil {
		return AiUsageLedgerRead{}, err
	}
	if cache != nil {
		if payload, err := marshalJSON(transactions); err == nil {
			_ = cache.SetEX(ctx, cacheKey(), string(payload), AIUsageCacheTTLSeconds*time.Second)
		}
	}
	return AiUsageLedgerRead{Transactions: transactions, Ledger: ledger}, nil
}
