package usage

import (
	"context"
	"errors"
	"net/http"
	"slices"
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

// History fetches and classifies Polar usage history.
type History struct {
	List    EventLister
	Sources CreditSourceReadsFactory
}

// NewHistory reads Polar through the shared billing client.
func NewHistory(env *core.Env) *History {
	client := billing.New(env)
	return &History{List: PolarEventLister(client), Sources: func(customerID string) CreditSourceReads { return NewPolarCreditSourceReads(client, customerID) }}
}

// FetchTransactions is fetchAiUsageTransactions: every ai_usage event in the
// window and the AI meter credits (with their verified purpose), newest first.
// Any provider failure fails the whole fetch, so the job retries.
func (h *History) FetchTransactions(ctx context.Context, customerID string, window Window) ([]Transaction, error) {
	transactions := map[string]Transaction{}
	var sourceEvents orderedEvents
	streams := []struct {
		name, source string
		normalize    func(map[string]any) (Transaction, bool)
	}{
		{"ai_usage", "user", NormalizeUsageEvent},
		{"meter.credited", "system", NormalizeCreditEvent},
		{"benefit.granted", "system", nil},
		{"benefit.cycled", "system", nil},
	}
	start, end := doc.JSTime(window.Start), doc.JSTime(window.End)
	for _, stream := range streams {
		complete := false
		for page := 1; page <= polarMaxPages; page++ {
			request := EventsRequest{CustomerID: customerID, Name: stream.name, Source: stream.source, Start: start, End: end, Page: page, Limit: polarPageSize}
			if stream.source == "system" {
				request.Start = start.Add(-CreditSourceMatchMS * time.Millisecond)
				request.End = end.Add(CreditSourceMatchMS * time.Millisecond)
			}
			result, err := h.List(ctx, request)
			if err != nil {
				return nil, err
			}
			for _, item := range result.Items {
				if item == nil {
					return nil, errTypeError
				}
				event, isObject := item.(map[string]any)
				if !isObject {
					continue
				}
				if id, ok := event["id"].(string); ok && stream.source == "system" {
					sourceEvents.set(id, event)
				}
				if stream.normalize == nil {
					continue
				}
				if t, ok := stream.normalize(event); ok {
					at, _ := ParseDate(t.OccurredAt)
					if !at.Before(start) && at.Before(end) {
						transactions[t.ID] = t
					}
				}
			}
			another := result.HasNextPage || len(result.Items) == polarPageSize
			if result.MaxPage != nil {
				another = float64(page) < *result.MaxPage
			}
			if !another {
				complete = true
				break
			}
		}
		if !complete {
			return nil, ErrHistoryTooLarge
		}
	}
	reads := h.Sources(customerID)
	sources, err := ClassifyCreditSources(ctx, customerID, sourceEvents.values(), reads)
	if err != nil {
		return nil, err
	}
	for _, s := range sources {
		if t, ok := transactions[creditSourceIDPrefix+s.EventID]; ok {
			kind := s.Type
			t.AdjustmentType = &kind
			transactions[t.ID] = t
		}
	}
	out := make([]Transaction, 0, len(transactions))
	for _, t := range transactions {
		out = append(out, t)
	}
	slices.SortStableFunc(out, TransactionOrder)
	return out, nil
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

// PolarEventLister lists events with GET /v1/events/.
func PolarEventLister(client *billing.Client) EventLister {
	return func(ctx context.Context, r EventsRequest) (EventsPage, error) {
		query := "customer_id=" + formEncode(r.CustomerID) + "&name=" + formEncode(r.Name) + "&source=" + formEncode(r.Source) +
			"&start_timestamp=" + formEncode(ISO(r.Start)) + "&end_timestamp=" + formEncode(ISO(r.End)) +
			"&page=" + strconv.Itoa(r.Page) + "&limit=" + strconv.Itoa(r.Limit) + "&sorting=-timestamp"
		pageCtx, cancel := context.WithTimeout(ctx, polarEventsTimeout)
		defer cancel()
		var body any
		if err := client.Request(pageCtx, http.MethodGet, "/v1/events/?"+query, nil, &body); err != nil {
			return EventsPage{}, polarError(pageCtx, "Polar event list", err)
		}
		return decodeEventsPage(body), nil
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
