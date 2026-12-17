package billing

import (
	"context"
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// FreeResetAction is the decision action returned for one Free account period.
type FreeResetAction string

const (
	FreeResetInitialize   FreeResetAction = "initialize"
	FreeResetSkip         FreeResetAction = "skip"
	FreeResetCompleteZero FreeResetAction = "complete_zero"
	FreeResetGrant        FreeResetAction = "grant"
)

// FreeResetRecord mirrors FreeCreditResetRecordLike. Period fields and Credits
// stay any because they are read from raw MongoDB documents and may be Dates,
// strings or numeric values in legacy rows.
type FreeResetRecord struct {
	PeriodStart any
	PeriodEnd   any
	Status      string
	Credits     any
	ExternalID  string
}

// FreeResetDecision mirrors FreeCreditResetDecision.
type FreeResetDecision struct {
	Action     FreeResetAction
	Credits    int64
	ExternalID string
}

// FreeResetDecisionInput mirrors decideFreeCreditReset input.
type FreeResetDecisionInput struct {
	UserID              string
	PeriodSource        string
	PeriodStartsAt      any
	Previous            *FreeResetRecord
	UsedCredits         int64
	MaximumResetCredits int64
}

// FreeCreditPeriod is the resolved [start, end) UTC calendar period.
type FreeCreditPeriod struct {
	Start time.Time
	End   time.Time
}

// ResolveFreeCreditPeriod returns the monthly period containing now for an
// account anchored at createdAt. It preserves the original UTC day/time and
// clamps to short months (Jan 31 -> Feb 28/29), reusing the same calendar
// helper as the AI usage receipts code.
func ResolveFreeCreditPeriod(anchor, now time.Time) (FreeCreditPeriod, bool) {
	anchor = dateMillis(anchor)
	now = dateMillis(now)
	if anchor.After(now) {
		return FreeCreditPeriod{}, false
	}
	monthOffset := (now.UTC().Year()-anchor.UTC().Year())*12 + int(now.UTC().Month()) - int(anchor.UTC().Month())
	start := addUTCCalendarMonths(anchor, monthOffset)
	if start.After(now) {
		monthOffset--
		start = addUTCCalendarMonths(anchor, monthOffset)
	}
	return FreeCreditPeriod{
		Start: start,
		End:   addUTCCalendarMonths(anchor, monthOffset+1),
	}, true
}

func addUTCCalendarMonths(anchor time.Time, months int) time.Time {
	anchor = anchor.UTC()
	targetMonth := int(anchor.Month()) - 1 + months
	year := anchor.Year() + targetMonth/12
	monthIndex := targetMonth % 12
	if monthIndex < 0 {
		monthIndex += 12
		year--
	}
	month := time.Month(monthIndex + 1)
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	day := anchor.Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(year, month, day, anchor.Hour(), anchor.Minute(), anchor.Second(), anchor.Nanosecond(), time.UTC)
}

// BuildFreeCreditResetExternalID mirrors buildFreeCreditResetExternalId.
func BuildFreeCreditResetExternalID(userID string, periodStart time.Time) string {
	return "free-credit-reset-" + userID + "-" + periodStart.UTC().Format("2006-01-02")
}

// DecideFreeCreditReset mirrors decideFreeCreditReset.
func DecideFreeCreditReset(input FreeResetDecisionInput) FreeResetDecision {
	if input.PeriodSource != "free_monthly" {
		return FreeResetDecision{Action: FreeResetSkip}
	}
	periodStartMS, ok := parseTimestamp(input.PeriodStartsAt)
	if !ok {
		return FreeResetDecision{Action: FreeResetSkip}
	}
	periodStart := time.UnixMilli(periodStartMS).UTC()
	externalID := BuildFreeCreditResetExternalID(input.UserID, periodStart)

	previousStartMS, hasPrevious := int64(0), false
	if input.Previous != nil {
		previousStartMS, hasPrevious = parseTimestamp(input.Previous.PeriodStart)
	}
	// Existing users are baselined into their current period on first rollout.
	// This prevents a one-time mid-cycle refill for every historical Free account.
	if !hasPrevious {
		return FreeResetDecision{Action: FreeResetInitialize, ExternalID: externalID}
	}
	if previousStartMS > periodStartMS {
		return FreeResetDecision{Action: FreeResetSkip}
	}
	// Finish an interrupted claim with its original key before considering a
	// later anniversary. The next scan can then process the current period.
	if input.Previous.Status == "pending" {
		pending := floorNumber(input.Previous.Credits)
		if pending > 0 {
			return FreeResetDecision{Action: FreeResetGrant, Credits: pending, ExternalID: input.Previous.ExternalID}
		}
		return FreeResetDecision{Action: FreeResetCompleteZero, ExternalID: input.Previous.ExternalID}
	}
	if previousStartMS == periodStartMS {
		return FreeResetDecision{Action: FreeResetSkip}
	}
	maximum := input.MaximumResetCredits
	if maximum < 0 {
		maximum = 0
	}
	used := input.UsedCredits
	if used < 0 {
		used = 0
	}
	credits := used
	if credits > maximum {
		credits = maximum
	}
	if credits > 0 {
		return FreeResetDecision{Action: FreeResetGrant, Credits: credits, ExternalID: externalID}
	}
	return FreeResetDecision{Action: FreeResetCompleteZero, ExternalID: externalID}
}

// FreeResetUsageInput identifies one closed anniversary period to read from
// Polar's live customer state and ai_usage event history.
type FreeResetUsageInput struct {
	CustomerID string
	UserID     string
	Start      time.Time
	End        time.Time
}

// PolarReadFunc reads one Polar GET path and returns its decoded JSON value.
type PolarReadFunc func(ctx context.Context, path string) (any, error)

// ReadFreeResetUsage mirrors readFreeResetUsage. read is injected for offline
// tests; PolarClient.ReadFreeResetUsage wires it to the real billing client.
func ReadFreeResetUsage(ctx context.Context, input FreeResetUsageInput, read PolarReadFunc, readStartedAt time.Time) (int64, error) {
	if input.CustomerID == "" || !input.Start.Before(input.End) {
		return 0, errors.New("Invalid Free reset window")
	}
	if read == nil {
		return 0, errors.New("Invalid Free reset window")
	}
	start := dateMillis(input.Start)
	end := dateMillis(input.End)
	readStarted := dateMillis(readStartedAt)

	state, err := read(ctx, "/v1/customers/"+encodeURIComponent(input.CustomerID)+"/state")
	if err != nil {
		return 0, err
	}
	stateID, _ := doc.Get(state, "id").(string)
	activeMeters, metersOK := arrayField(state, "active_meters")
	activeSubscriptions, subscriptionsOK := arrayField(state, "active_subscriptions")
	if stateID != input.CustomerID ||
		jsTruthy(doc.Get(state, "deleted_at")) ||
		externalIDMismatch(doc.Get(state, "external_id"), input.UserID) ||
		!metersOK || !subscriptionsOK ||
		subscriptionsMissingProduct(activeSubscriptions) ||
		metersMissingID(activeMeters) {
		return 0, errors.New("Invalid Polar customer state for Free reset")
	}
	// Polar cycles native plan benefits itself, including legacy Free subscriptions.
	if IncludesPolarPlanCredits(activeSubscriptions) {
		return 0, nil
	}
	var meters []any
	for _, meter := range activeMeters {
		if id, ok := doc.Get(meter, "meter_id").(string); ok && id == AICreditsMeterID {
			meters = append(meters, meter)
		}
	}
	if len(meters) > 1 {
		return 0, errors.New("Ambiguous Polar credit consumption")
	}
	if len(meters) == 0 {
		return 0, nil
	}
	meter := meters[0]
	consumed, consumedOK := numberValue(doc.Get(meter, "consumed_units"))
	packsRaw, packsOK := numberValue(doc.Get(meter, "credited_units"))
	if !consumedOK || !packsOK || !isSafeInteger(packsRaw) || packsRaw < 0 {
		return 0, errors.New("Invalid Polar credit meter for Free reset")
	}
	packs := packsRaw
	if consumed <= 0 {
		return 0, nil
	}

	// Freeze the upper bound across pages. Include new-period debits reflected
	// in the meter so we can take them out of the refill ceiling.
	untilValue := doc.Get(meter, "modified_at")
	if untilValue == nil {
		untilValue = doc.Get(meter, "created_at")
	}
	if untilValue == nil {
		untilValue = readStarted
	}
	untilMS, ok := parseTimestamp(untilValue)
	if !ok {
		return 0, errors.New("Invalid Polar meter timestamp")
	}
	until := time.UnixMilli(untilMS).UTC()
	startMS := start.UnixMilli()
	endMS := end.UnixMilli()
	untilMS = until.UnixMilli()
	floorRefill := func(deficit float64) float64 {
		value := deficit - packs
		if value < 0 {
			return 0
		}
		return value
	}
	if until.Before(start) {
		return int64(math.Floor(math.Min(float64(AICreditsFreeLimit), floorRefill(consumed)))), nil
	}
	query := "customer_id=" + url.QueryEscape(input.CustomerID) +
		"&name=ai_usage" +
		"&source=user" +
		"&sorting=-timestamp" +
		"&start_timestamp=" + url.QueryEscape(formatJSIso(time.UnixMilli(startMS-1).UTC())) +
		"&end_timestamp=" + url.QueryEscape(formatJSIso(time.UnixMilli(untilMS+1).UTC())) +
		"&limit=100"

	spent := 0.0
	newPeriodNet := 0.0
	var total *int64
	lastTimestamp := int64(math.MaxInt64)
	seen := make(map[string]struct{})
	for page := 1; page <= 100; page++ {
		response, err := read(ctx, "/v1/events/?"+query+"&page="+strconv.Itoa(page))
		if err != nil {
			return 0, err
		}
		items, itemsOK := arrayField(response, "items")
		paginationRaw := doc.Get(response, "pagination")
		if !itemsOK || paginationRaw == nil || !jsTruthy(paginationRaw) {
			return 0, errors.New("Missing Polar usage history for Free reset")
		}
		pagination := doc.Map(response, "pagination")
		if pagination == nil {
			pagination = bson.M{}
		}
		var more bool
		if _, hasNext := pagination["has_next_page"]; hasNext {
			value, ok := pagination["has_next_page"].(bool)
			if !ok || total != nil || len(items) > 100 || (value && len(items) != 100) {
				return 0, errors.New("Invalid Polar usage cursor for Free reset")
			}
			more = value
		} else {
			count, ok := safeIntegerValue(doc.Get(pagination, "total_count"))
			if !ok || count < 0 || (page > 1 && (total == nil || count != *total)) {
				return 0, errors.New("Incomplete Polar usage history for Free reset")
			}
			maxPageValue, maxPageOK := numberValue(doc.Get(pagination, "max_page"))
			if !maxPageOK {
				return 0, errors.New("Incomplete Polar usage history for Free reset")
			}
			if count > 0 {
				expectedMax := float64((count + 99) / 100)
				if maxPageValue != expectedMax {
					return 0, errors.New("Incomplete Polar usage history for Free reset")
				}
			} else if maxPageValue != 0 && maxPageValue != 1 {
				return 0, errors.New("Incomplete Polar usage history for Free reset")
			}
			expectedItems := int64(100)
			remaining := count - int64(len(seen))
			if remaining < expectedItems {
				expectedItems = remaining
			}
			if int64(len(items)) != expectedItems {
				return 0, errors.New("Incomplete Polar usage history for Free reset")
			}
			totalCopy := count
			total = &totalCopy
			more = float64(page) < maxPageValue
		}
		for _, item := range items {
			metadata := doc.Map(item, "metadata")
			eventMap := doc.Map(item)
			var row *polarUsageRow
			if eventMap != nil {
				row = normalizePolarUsageEvent(eventMap)
			}
			customerID, customerOK := doc.Get(item, "customer_id").(string)
			itemID := doc.Get(item, "id")
			atMS, atOK := parseTimestamp(doc.Get(item, "timestamp"))
			_, creditsStrictOK := numberValue(doc.Get(metadata, "credits"))
			entryKindAllowed := true
			if metadata != nil {
				if kindValue, exists := metadata["entry_kind"]; exists {
					kind, ok := kindValue.(string)
					entryKindAllowed = ok && (kind == "usage" || kind == "adjustment")
				}
			}
			idKey := seenKey(itemID)
			_, duplicate := seen[idKey]
			if row == nil || !creditsStrictOK || !customerOK || customerID != input.CustomerID ||
				!jsTruthy(itemID) || duplicate || !atOK || atMS > lastTimestamp ||
				!entryKindAllowed {
				return 0, errors.New("Invalid Polar usage event for Free reset")
			}
			seen[idKey] = struct{}{}
			lastTimestamp = atMS
			if atMS < startMS {
				continue
			}
			if atMS >= endMS {
				newPeriodNet += row.Credits
			} else if row.Credits > 0 && row.EntryKind == "usage" && row.Category != "credit_adjustment" {
				spent += row.Credits
			}
		}
		deficit := consumed - math.Max(0, newPeriodNet)
		ceiling := math.Max(0, math.Min(float64(AICreditsFreeLimit), deficit))
		// Never repay historical pack spend. If a past overage left less than
		// 25k even with zero pack remainder, let that shortfall recover.
		eligible := math.Max(spent, floorRefill(deficit))
		if !more || (lastTimestamp < endMS && eligible >= ceiling) {
			return int64(math.Floor(math.Min(ceiling, eligible))), nil
		}
	}
	return 0, errors.New("Polar usage history exceeds Free reset page limit")
}

// ReadFreeResetUsage reads live Polar state and event pages with the 10 s
// per-request timeout from free_credit_reset_usage.ts.
func (c *PolarClient) ReadFreeResetUsage(ctx context.Context, input FreeResetUsageInput, readStartedAt time.Time) (int64, error) {
	return ReadFreeResetUsage(ctx, input, func(ctx context.Context, path string) (any, error) {
		return c.Get(ctx, path, 10*time.Second)
	}, readStartedAt)
}

type polarUsageRow struct {
	Credits   float64
	EntryKind string
	Category  string
}

// normalizePolarUsageEvent mirrors the receipt-safe parsing used by
// readFreeResetUsage: only ai_usage/user events with a valid timestamp and
// finite numeric credits produce a row.
func normalizePolarUsageEvent(event map[string]any) *polarUsageRow {
	if doc.String(event, "name") != "ai_usage" || doc.String(event, "source") != "user" {
		return nil
	}
	if _, ok := parseTimestamp(doc.Get(event, "timestamp")); !ok {
		return nil
	}
	metadata := doc.Map(event, "metadata")
	if metadata == nil {
		metadata = bson.M{}
	}
	credits, ok := finiteNumber(metadata["credits"])
	if !ok {
		return nil
	}
	entryKind := "usage"
	if kind, ok := metadata["entry_kind"].(string); (ok && kind == "adjustment") || credits < 0 {
		entryKind = "adjustment"
	}
	return &polarUsageRow{
		Credits:   credits,
		EntryKind: entryKind,
		Category:  receiptCategory(metadata["category"]),
	}
}

func finiteNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case nil:
		return 0, false
	case bool:
		return 0, false
	case string:
		if typed == "" {
			return 0, false
		}
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return 0, false
		}
		return parsed, true
	default:
		number, ok := numberValue(value)
		if !ok {
			return 0, false
		}
		return number, true
	}
}

func receiptCategory(value any) string {
	category, ok := value.(string)
	if !ok {
		return "uncategorized"
	}
	switch category {
	case "tts", "ai_chat", "ai_agent", "memory", "clip_recommendation", "credit_adjustment", "other":
		return category
	default:
		return "uncategorized"
	}
}

func subscriptionsMissingProduct(subscriptions []any) bool {
	for _, subscription := range subscriptions {
		if !jsTruthy(doc.Get(subscription, "product_id")) {
			return true
		}
	}
	return false
}

func metersMissingID(meters []any) bool {
	for _, meter := range meters {
		if !jsTruthy(doc.Get(meter, "meter_id")) {
			return true
		}
	}
	return false
}

func externalIDMismatch(value any, userID string) bool {
	if !jsTruthy(value) {
		return false
	}
	text, ok := value.(string)
	return !ok || text != userID
}

// jsTruthy matches JavaScript truthiness for decoded JSON values.
func jsTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0 && !math.IsNaN(v)
	case float32:
		return v != 0 && !math.IsNaN(float64(v))
	case int:
		return v != 0
	case int8:
		return v != 0
	case int16:
		return v != 0
	case int32:
		return v != 0
	case int64:
		return v != 0
	case uint:
		return v != 0
	case uint8:
		return v != 0
	case uint16:
		return v != 0
	case uint32:
		return v != 0
	case uint64:
		return v != 0
	default:
		return true
	}
}

func seenKey(value any) string {
	switch v := value.(type) {
	case nil:
		return "nil"
	case string:
		return "s:" + v
	default:
		return "o:" + strconv.FormatInt(int64(len(strconv.Quote(toString(value)))), 10) + ":" + toString(value)
	}
}

func toString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		return ""
	}
}

// numberValue accepts only Go numeric primitives (JSON numbers), matching
// Number.isFinite/Number.isSafeInteger checks that reject strings and booleans.
func numberValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return v, true
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case int:
		return float64(v), true
	case int8:
		return float64(v), true
	case int16:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	case uint:
		return float64(v), true
	case uint8:
		return float64(v), true
	case uint16:
		return float64(v), true
	case uint32:
		return float64(v), true
	case uint64:
		return float64(v), true
	default:
		return 0, false
	}
}

func isSafeInteger(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) &&
		math.Trunc(value) == value && math.Abs(value) <= 9007199254740991
}

func safeIntegerValue(value any) (int64, bool) {
	number, ok := numberValue(value)
	if !ok || !isSafeInteger(number) {
		return 0, false
	}
	return int64(number), true
}

func floorNumber(value any) int64 {
	number := numberOrZero(value)
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0
	}
	floored := math.Floor(number)
	if floored <= 0 {
		return 0
	}
	if floored >= 9223372036854775807.0 {
		return math.MaxInt64
	}
	return int64(floored)
}

func numberOrZero(value any) float64 {
	switch v := value.(type) {
	case nil:
		return 0
	case bool:
		if v {
			return 1
		}
		return 0
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return 0
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return 0
		}
		return parsed
	default:
		number, ok := numberValue(value)
		if !ok {
			return 0
		}
		return number
	}
}

func parseTimestamp(value any) (int64, bool) {
	if value == nil {
		return 0, false
	}
	switch v := value.(type) {
	case time.Time:
		if v.IsZero() {
			return 0, false
		}
		return dateMillis(v).UnixMilli(), true
	case *time.Time:
		if v == nil || v.IsZero() {
			return 0, false
		}
		return dateMillis(*v).UnixMilli(), true
	case bson.DateTime:
		return v.Time().UTC().Truncate(time.Millisecond).UnixMilli(), true
	case string:
		if v == "" {
			return 0, false
		}
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return 0, false
		}
		for _, layout := range []string{
			time.RFC3339Nano,
			"2006-01-02T15:04:05.999999999Z0700",
			"2006-01-02T15:04:05Z0700",
			"2006-01-02T15:04:05.999999999",
			"2006-01-02T15:04:05",
			"2006-01-02",
		} {
			parsed, err := time.Parse(layout, trimmed)
			if err == nil {
				return dateMillis(parsed).UnixMilli(), true
			}
		}
		return 0, false
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v == 0 {
			return 0, false
		}
		return int64(math.Trunc(v)), true
	case float32:
		return parseTimestamp(float64(v))
	case int:
		if v == 0 {
			return 0, false
		}
		return int64(v), true
	case int64:
		if v == 0 {
			return 0, false
		}
		return v, true
	case int32:
		if v == 0 {
			return 0, false
		}
		return int64(v), true
	default:
		return 0, false
	}
}

func dateMillis(value time.Time) time.Time {
	return value.UTC().Truncate(time.Millisecond)
}

func formatJSIso(value time.Time) string {
	return value.UTC().Format("2006-01-02T15:04:05.000Z")
}

// encodeURIComponent matches JavaScript encodeURIComponent for path segments.
func encodeURIComponent(value string) string {
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') ||
			(b >= '0' && b <= '9') || strings.IndexByte("-_.!~*'()", b) >= 0 {
			out.WriteByte(b)
			continue
		}
		out.WriteByte('%')
		out.WriteByte(hex[b>>4])
		out.WriteByte(hex[b&0x0f])
	}
	return out.String()
}
