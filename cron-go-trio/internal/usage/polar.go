package usage

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
)

// Polar history limits (ai_usage_receipts.ts).
const (
	polarPageSize        = 100
	polarMaxPages        = 100
	CreditSourceMatchMS  = 5_000
	polarEventsTimeout   = 30 * time.Second
	polarLookupTimeout   = 15 * time.Second
	creditSourceIDPrefix = "polar-credit:"
)

// ErrHistoryTooLarge keeps the TypeScript limit message.
var ErrHistoryTooLarge = errors.New("Usage history is too large for this date range")

// polarNumber is finiteNumber in ai_usage_receipts.ts: null, undefined, ”
// and booleans are not numbers.
func polarNumber(value any, present bool) *float64 {
	if !present || value == nil || value == "" {
		return nil
	}
	if _, isBool := value.(bool); isBool {
		return nil
	}
	n := jsToNumber(value, true)
	if !doc.IsFinite(n) {
		return nil
	}
	return &n
}

func safeText(value any, fallback string, maxLength int) string {
	s, ok := value.(string)
	if !ok {
		return fallback
	}
	s = doc.TrimSpace(s)
	if !safeToken(s) {
		return fallback
	}
	return doc.LimitRunes(s, maxLength)
}

func optionalSafeText(value any) *string {
	s, ok := value.(string)
	if !ok {
		return nil
	}
	s = doc.TrimSpace(s)
	if !safeToken(s) {
		return nil
	}
	s = doc.LimitRunes(s, 128)
	return &s
}

func receiptCategory(value any) string {
	if s, ok := value.(string); ok && s != "uncategorized" && validCategories[s] {
		return s
	}
	return "uncategorized"
}

func eventTime(event map[string]any) (time.Time, bool) {
	v, ok := event["timestamp"]
	text := ""
	if jsTruthy(v, ok) {
		text = jsToString(v)
	}
	return ParseDate(text)
}

func metadataOf(event map[string]any) map[string]any {
	if m, ok := event["metadata"].(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// NormalizeUsageEvent is normalizePolarUsageEvent; ok is false for events
// that are not user ai_usage events or that carry no valid credits.
func NormalizeUsageEvent(event map[string]any) (Transaction, bool) {
	if event["name"] != "ai_usage" || event["source"] != "user" {
		return Transaction{}, false
	}
	timestamp, ok := eventTime(event)
	if !ok {
		return Transaction{}, false
	}
	metadata := metadataOf(event)
	creditsRaw, hasCredits := metadata["credits"]
	credits := polarNumber(creditsRaw, hasCredits)
	if credits == nil {
		return Transaction{}, false
	}
	schemaRaw, hasSchema := metadata["schema_version"]
	schema := polarNumber(schemaRaw, hasSchema)
	entryID := optionalSafeText(metadata["entry_id"])
	if entryID == nil {
		entryID = optionalSafeText(event["id"])
	}
	if entryID == nil {
		entryID = strPtr("usage-" + strconv.FormatInt(timestamp.UnixMilli(), 10))
	}
	entryKind := "usage"
	if metadata["entry_kind"] == "adjustment" || *credits < 0 {
		entryKind = "adjustment"
	}
	quantityRaw, hasQuantity := metadata["quantity"]
	discount, listCredits := receiptDiscount(metadata["discount"], metadata["credits_list"], *credits)
	return Transaction{
		ID:         *entryID,
		RequestID:  optionalSafeText(metadata["request_id"]),
		OccurredAt: ISO(timestamp),
		EntryKind:  entryKind,
		Category:   receiptCategory(metadata["category"]),
		Operation:  safeText(metadata["operation"], "usage", 96),
		Source:     optionalSafeText(metadata["usage_source"]),
		AdjustmentType: ClassifyAdjustment(AdjustmentInput{
			EntryKind: entryKind, Operation: metadata["operation"], Source: metadata["usage_source"], Reason: metadata["reason"],
		}),
		Provider:     safeText(metadata["provider"], "unknown", 96),
		Model:        optionalSafeText(metadata["model"]),
		Quantity:     polarNumber(quantityRaw, hasQuantity),
		Unit:         oneOf(metadata["unit"], "characters", "tokens", "minutes"),
		Credits:      *credits,
		ResourceType: oneOf(metadata["resource_type"], "speech", "voice_preview", "llm_generation", "vod_analysis"),
		ResourceID:   optionalSafeText(metadata["resource_id"]),
		Itemized:     schema != nil && *schema == 1,
		Discount:     discount,
		ListCredits:  listCredits,
	}, true
}

func meterIDOf(m map[string]any) any {
	if v, ok := m["meterId"]; ok && v != nil {
		return v
	}
	return m["meter_id"]
}

// NormalizeCreditEvent is normalizePolarCreditEvent: reporting only, since
// Polar already applied these credits. Never ingest it as usage.
func NormalizeCreditEvent(event map[string]any) (Transaction, bool) {
	if event["name"] != "meter.credited" || event["source"] != "system" {
		return Transaction{}, false
	}
	id := optionalSafeText(event["id"])
	timestamp, okTime := eventTime(event)
	metadata := metadataOf(event)
	units, unitsOK := metadata["units"].(float64)
	rollover, rolloverOK := metadata["rollover"].(bool)
	if id == nil || !okTime || meterIDOf(metadata) != billing.MeterID || !unitsOK || !doc.IsFinite(units) || units <= 0 || !rolloverOK {
		return Transaction{}, false
	}
	operation := "period_credit_grant"
	if rollover {
		operation = "permanent_credit_grant"
	}
	return Transaction{
		ID: creditSourceIDPrefix + *id, OccurredAt: ISO(timestamp), EntryKind: "adjustment", Category: "credit_adjustment",
		Operation: operation, Source: strPtr("polar_meter_credit"), AdjustmentType: strPtr("native_grant"), Provider: "polar",
		Credits: -units, Itemized: true,
	}, true
}

// EventsRequest is one page request of Polar's event list.
type EventsRequest struct {
	CustomerID, Name, Source string
	Start, End               time.Time
	Page, Limit              int
}

// EventsPage is one decoded page: items stay raw JSON values.
type EventsPage struct {
	Items       []any
	MaxPage     *float64
	HasNextPage bool
}

// EventLister lists one page of a customer's Polar events.
type EventLister func(ctx context.Context, request EventsRequest) (EventsPage, error)

// TransactionOrder sorts newest first, then by ID descending (localeCompare).
func TransactionOrder(a, b Transaction) int {
	if c := localeCompare(b.OccurredAt, a.OccurredAt); c != 0 {
		return c
	}
	return localeCompare(b.ID, a.ID)
}

// orderedEvents is a Map keyed by event ID in first-insertion order.
type orderedEvents struct {
	order []string
	byID  map[string]map[string]any
}

func (o *orderedEvents) set(id string, event map[string]any) {
	if o.byID == nil {
		o.byID = map[string]map[string]any{}
	}
	if _, ok := o.byID[id]; !ok {
		o.order = append(o.order, id)
	}
	o.byID[id] = event
}

func (o *orderedEvents) values() []map[string]any {
	out := make([]map[string]any, len(o.order))
	for i, id := range o.order {
		out[i] = o.byID[id]
	}
	return out
}

// polarError keeps provider bodies and URLs out of errors and logs.
func polarError(ctx context.Context, operation string, err error) error {
	var httpErr *billing.HTTPError
	switch {
	case errors.As(err, &httpErr):
		return errors.New(operation + " failed with HTTP " + strconv.Itoa(httpErr.Status))
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		return errors.New(operation + " timed out")
	}
	return errors.New(operation + " failed")
}

var polarRateLimitBackoffs = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}

// PolarEventLister lists events with GET /v1/events/.
func PolarEventLister(client *billing.Client) EventLister {
	return polarEventLister(client, nil)
}

func polarEventLister(client *billing.Client, clock core.Clock) EventLister {
	return func(ctx context.Context, r EventsRequest) (EventsPage, error) {
		query := "customer_id=" + formEncode(r.CustomerID) + "&name=" + formEncode(r.Name) + "&source=" + formEncode(r.Source) +
			"&start_timestamp=" + formEncode(ISO(r.Start)) + "&end_timestamp=" + formEncode(ISO(r.End)) +
			"&page=" + strconv.Itoa(r.Page) + "&limit=" + strconv.Itoa(r.Limit) + "&sorting=-timestamp"
		path := "/v1/events/?" + query
		for attempt := 0; ; attempt++ {
			pageCtx, cancel := context.WithTimeout(ctx, polarEventsTimeout)
			var body any
			err := client.Request(pageCtx, http.MethodGet, path, nil, &body)
			if err == nil {
				cancel()
				return decodeEventsPage(body), nil
			}
			var httpErr *billing.HTTPError
			rateLimited := clock != nil && errors.As(err, &httpErr) && httpErr.Status == http.StatusTooManyRequests && attempt < len(polarRateLimitBackoffs)
			if !rateLimited {
				safeErr := polarError(pageCtx, "Polar event list", err)
				cancel()
				return EventsPage{}, safeErr
			}
			cancel()
			if sleepErr := clock.Sleep(ctx, polarRateLimitBackoffs[attempt]); sleepErr != nil {
				return EventsPage{}, polarError(ctx, "Polar event list", sleepErr)
			}
		}
	}
}

func decodeEventsPage(body any) EventsPage {
	var page EventsPage
	object, _ := body.(map[string]any)
	if items, ok := object["items"].([]any); ok {
		page.Items = items
	}
	pagination, _ := object["pagination"].(map[string]any)
	for _, key := range []string{"maxPage", "max_page"} {
		if v, ok := pagination[key].(float64); ok {
			page.MaxPage = &v
			break
		}
	}
	for _, key := range []string{"hasNextPage", "has_next_page"} {
		if v, ok := pagination[key].(bool); ok {
			page.HasNextPage = v
			break
		}
	}
	return page
}
