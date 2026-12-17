package freereset

import (
	"context"
	"errors"
	"math"
	"net/url"
	"strconv"
	"time"

	"dimacron/internal/billing"
)

type Reader interface {
	Get(context.Context, string, any) error
}

type meter struct {
	ID       string   `json:"meter_id"`
	Consumed *float64 `json:"consumed_units"`
	Credited *float64 `json:"credited_units"`
	Modified *string  `json:"modified_at"`
	Created  *string  `json:"created_at"`
}
type customerState struct {
	ID            string           `json:"id"`
	ExternalID    string           `json:"external_id"`
	Deleted       string           `json:"deleted_at"`
	Subscriptions []map[string]any `json:"active_subscriptions"`
	Meters        []meter          `json:"active_meters"`
}

func get(ctx context.Context, r Reader, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return r.Get(ctx, path, out)
}

func safeCount(v float64) bool { return v >= 0 && v <= 9007199254740991 && math.Trunc(v) == v }

func (s customerState) creditMeter(customer, user string) (*meter, error) {
	invalid := errors.New("invalid Polar customer state for Free reset")
	if s.ID != customer || s.Deleted != "" || (s.ExternalID != "" && s.ExternalID != user) || s.Subscriptions == nil || s.Meters == nil {
		return nil, invalid
	}
	for _, sub := range s.Subscriptions {
		if id, _ := sub["product_id"].(string); id == "" {
			return nil, invalid
		}
	}
	for _, m := range s.Meters {
		if m.ID == "" {
			return nil, invalid
		}
	}
	if billing.IncludesPlanCredits(s.Subscriptions) {
		return nil, nil
	}
	var matched *meter
	for i := range s.Meters {
		if s.Meters[i].ID != billing.MeterID {
			continue
		}
		if matched != nil {
			return nil, errors.New("ambiguous Polar credit consumption")
		}
		matched = &s.Meters[i]
	}
	if matched != nil && (matched.Consumed == nil || math.IsNaN(*matched.Consumed) || math.IsInf(*matched.Consumed, 0) || matched.Credited == nil || !safeCount(*matched.Credited)) {
		return nil, errors.New("invalid Polar credit meter for Free reset")
	}
	return matched, nil
}

const (
	pageSize        = 100
	maxPages        = 100
	timestampLayout = "2006-01-02T15:04:05.000Z"
)

type event struct {
	ID         string         `json:"id"`
	CustomerID string         `json:"customer_id"`
	Name       string         `json:"name"`
	Source     string         `json:"source"`
	Timestamp  string         `json:"timestamp"`
	Metadata   map[string]any `json:"metadata"`
}

type usagePage struct {
	Items      []event        `json:"items"`
	Pagination map[string]any `json:"pagination"`
}

type history struct {
	seen          map[string]bool
	total         *int
	last          time.Time
	spent, newNet float64
}

func (h *history) validatePage(p usagePage, page int) (bool, error) {
	invalid := errors.New("incomplete Polar usage history for Free reset")
	if p.Items == nil || p.Pagination == nil {
		return false, invalid
	}
	n := len(p.Items)
	if v, ok := p.Pagination["has_next_page"]; ok {
		more, valid := v.(bool)
		if !valid || h.total != nil || n > pageSize || (more && n != pageSize) {
			return false, invalid
		}
		return more, nil
	}
	count, hasCount := p.Pagination["total_count"].(float64)
	pages, hasPages := p.Pagination["max_page"].(float64)
	if !hasCount || !hasPages || !safeCount(count) || (page > 1 && (h.total == nil || *h.total != int(count))) ||
		(pages != math.Ceil(count/pageSize) && !(count == 0 && pages == 1)) || n != min(pageSize, int(count)-len(h.seen)) {
		return false, invalid
	}
	total := int(count)
	h.total = &total
	return page < int(pages), nil
}

func (h *history) add(item event, customer string, period Period) error {
	at, err := time.Parse(time.RFC3339Nano, item.Timestamp)
	at = at.Truncate(time.Millisecond)
	credits, numeric := item.Metadata["credits"].(float64)
	kind, specified := item.Metadata["entry_kind"]
	if err != nil || item.Name != "ai_usage" || item.Source != "user" || item.CustomerID != customer ||
		item.ID == "" || h.seen[item.ID] || !numeric || math.IsNaN(credits) || math.IsInf(credits, 0) ||
		(!h.last.IsZero() && at.After(h.last)) || (specified && kind != "usage" && kind != "adjustment") {
		return errors.New("invalid Polar usage event for Free reset")
	}
	h.seen[item.ID] = true
	h.last = at
	switch {
	case at.Before(period.Start):
	case !at.Before(period.End):
		h.newNet += credits
	case credits > 0 && kind != "adjustment" && item.Metadata["category"] != "credit_adjustment":
		h.spent += credits
	}
	return nil
}

// ReadUsage reads Polar's own closed-period history because local receipts can
// expire before the next anniversary. Freeze the upper bound across all pages.
func ReadUsage(ctx context.Context, r Reader, customer, user string, period Period, started time.Time) (float64, error) {
	if customer == "" || !period.Start.Before(period.End) {
		return 0, errors.New("invalid Free reset window")
	}
	var state customerState
	if err := get(ctx, r, "/v1/customers/"+url.PathEscape(customer)+"/state", &state); err != nil {
		return 0, err
	}
	m, err := state.creditMeter(customer, user)
	if err != nil || m == nil || *m.Consumed <= 0 {
		return 0, err
	}
	until := started
	stamp := m.Modified
	if stamp == nil {
		stamp = m.Created
	}
	if stamp != nil {
		until, err = time.Parse(time.RFC3339Nano, *stamp)
		if err != nil {
			return 0, errors.New("invalid Polar meter timestamp")
		}
	}
	until = until.UTC().Truncate(time.Millisecond)
	consumed, packs := *m.Consumed, *m.Credited
	if until.Before(period.Start) {
		return math.Floor(min(float64(billing.FreeLimit), max(0, consumed-packs))), nil
	}
	q := url.Values{
		"customer_id": {customer}, "name": {"ai_usage"}, "source": {"user"}, "sorting": {"-timestamp"},
		"start_timestamp": {period.Start.UTC().Add(-time.Millisecond).Format(timestampLayout)},
		"end_timestamp":   {until.Add(time.Millisecond).Format(timestampLayout)}, "limit": {strconv.Itoa(pageSize)},
	}
	path := "/v1/events/?" + q.Encode() + "&page="
	h := history{seen: make(map[string]bool)}
	for page := 1; page <= maxPages; page++ {
		var p usagePage
		if err = get(ctx, r, path+strconv.Itoa(page), &p); err != nil {
			return 0, err
		}
		more, err := h.validatePage(p, page)
		if err != nil {
			return 0, err
		}
		for _, item := range p.Items {
			if err = h.add(item, customer, period); err != nil {
				return 0, err
			}
		}
		// Never repay a historical pack debit. Restore a shortfall below Free
		// even in an idle month, and exclude all new-period net spending.
		deficit := consumed - max(0, h.newNet)
		ceiling := max(0, min(float64(billing.FreeLimit), deficit))
		eligible := max(h.spent, max(0, deficit-packs))
		if !more || (h.last.Before(period.End) && eligible >= ceiling) {
			return math.Floor(min(ceiling, eligible)), nil
		}
	}
	return 0, errors.New("Polar usage history exceeds Free reset page limit")
}
