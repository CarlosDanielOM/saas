package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/polarhttp"
)

// PolarHTTPError preserves the provider's HTTP status for read failures.
type PolarHTTPError struct {
	Status int
}

func (e *PolarHTTPError) Error() string {
	return fmt.Sprintf("Polar API request failed with status %d", e.Status)
}

// GiftProviderError mirrors GiftProviderError in credit_gift_provider.ts.
type GiftProviderError struct {
	Status int
}

func (e *GiftProviderError) Error() string {
	return fmt.Sprintf("Gift provider request failed (%d)", e.Status)
}

// PolarHTTP is the shared read-only Polar reporting client. Billing writes
// stay with platform.Polar.
type PolarHTTP struct {
	Doer platform.Doer
	Vars platform.Vars
}

// NewPolarHTTP constructs a Polar reporting client over the platform HTTP doer.
func NewPolarHTTP(doer platform.Doer, vars platform.Vars) *PolarHTTP {
	if vars == nil {
		vars = platform.OSVars{}
	}
	return &PolarHTTP{Doer: doer, Vars: vars}
}

func (p *PolarHTTP) baseURL() string {
	return polarhttp.BaseURL(p.Vars)
}

type polarRequestBehavior struct {
	timeout     time.Duration
	tokenError  string
	gift        bool
	redirectErr bool
}

func (p *PolarHTTP) request(ctx context.Context, method, path string, body any, out any, behavior polarRequestBehavior) error {
	var doer platform.Doer
	var vars platform.Vars
	if p != nil {
		doer = p.Doer
		vars = p.Vars
	}
	headers := map[string]string(nil)
	if behavior.redirectErr {
		headers = map[string]string{"Accept": "application/json"}
	}
	err := polarhttp.Do(ctx, polarhttp.Request{
		Method: method, Path: path, Body: body, Headers: headers, Out: out,
		Vars: vars, Doer: doer, Timeout: behavior.timeout, TokenError: behavior.tokenError,
		RejectRedirects: behavior.redirectErr,
	})
	if err == nil {
		return nil
	}
	var statusErr *polarhttp.StatusError
	if errors.As(err, &statusErr) {
		if behavior.gift {
			return &GiftProviderError{Status: statusErr.Status}
		}
		return &PolarHTTPError{Status: statusErr.Status}
	}
	if behavior.gift && polarhttp.IsConnectionError(err) {
		return errors.New("Gift provider connection interrupted")
	}
	return err
}

// GiftRequest mirrors giftPolarRequest (redirect:error, 15s timeout and exact
// error messages).
func (p *PolarHTTP) GiftRequest(ctx context.Context, method, path string, body any, out any) error {
	return p.request(ctx, method, path, body, out, polarRequestBehavior{
		timeout: 15 * time.Second, tokenError: "Gift provider is not configured",
		gift: true, redirectErr: true,
	})
}

// ListUsageEvents implements PolarUsageEventsList over GET /v1/events.
func (p *PolarHTTP) ListUsageEvents(ctx context.Context, request PolarEventsListRequest) (PolarEventsPage, error) {
	query := url.Values{}
	query.Set("customer_id", request.CustomerID)
	query.Set("name", request.Name)
	query.Set("source", request.Source)
	query.Set("start_timestamp", isoMillis(request.StartTimestamp))
	query.Set("end_timestamp", isoMillis(request.EndTimestamp))
	query.Set("page", itoa(request.Page))
	query.Set("limit", itoa(request.Limit))
	if len(request.Sorting) > 0 {
		query.Set("sorting", strings.Join(request.Sorting, ","))
	}
	var raw struct {
		Items      []AiUsageEvent  `json:"items"`
		Pagination PolarPagination `json:"pagination"`
	}
	if err := p.request(ctx, http.MethodGet, "/v1/events/?"+query.Encode(), nil, &raw, polarRequestBehavior{
		timeout: 10 * time.Second, tokenError: "POLARSH_OAT is not set",
	}); err != nil {
		return PolarEventsPage{}, err
	}
	page := PolarEventsPage{Items: raw.Items, Pagination: raw.Pagination}
	if page.Items == nil {
		page.Items = []AiUsageEvent{}
	}
	return page, nil
}

// GetCustomerStateRaw returns the raw /v1/customers/{id}/state document.
func (p *PolarHTTP) GetCustomerStateRaw(ctx context.Context, customerID string) (map[string]any, error) {
	var raw map[string]any
	if err := p.request(ctx, http.MethodGet, "/v1/customers/"+url.PathEscape(customerID)+"/state", nil, &raw, polarRequestBehavior{
		timeout: 10 * time.Second, tokenError: "POLARSH_OAT is not set",
	}); err != nil {
		return nil, err
	}
	if raw == nil {
		raw = map[string]any{}
	}
	return raw, nil
}

// GetCustomerState converts the raw state into active subscription periods.
func (p *PolarHTTP) GetCustomerState(ctx context.Context, customerID string) (PolarCustomerState, error) {
	raw, err := p.GetCustomerStateRaw(ctx, customerID)
	if err != nil {
		return PolarCustomerState{}, err
	}
	state := PolarCustomerState{ActiveSubscriptions: make([]PolarSubscriptionPeriod, 0)}
	for _, item := range doc.Array(raw, "active_subscriptions") {
		entry := map[string]any(nil)
		if m, ok := item.(map[string]any); ok {
			entry = m
		} else {
			entry = map[string]any{}
		}
		period := PolarSubscriptionPeriod{}
		if status, ok := entry["status"].(string); ok {
			period.Status = &status
		}
		period.CurrentPeriodStart = firstPresent(entry, "current_period_start", "currentPeriodStart")
		period.CurrentPeriodEnd = firstPresent(entry, "current_period_end", "currentPeriodEnd")
		state.ActiveSubscriptions = append(state.ActiveSubscriptions, period)
	}
	return state, nil
}

// ReadPath performs one read-only Polar GET for reporting helpers that need
// the raw JSON shape (for example free-credit reset usage history).
func (p *PolarHTTP) ReadPath(ctx context.Context, path string) (any, error) {
	var raw any
	if err := p.request(ctx, http.MethodGet, path, nil, &raw, polarRequestBehavior{
		timeout: 10 * time.Second, tokenError: "POLARSH_OAT is not set",
	}); err != nil {
		return nil, err
	}
	return raw, nil
}

func firstPresent(values map[string]any, keys ...string) any {
	for _, key := range keys {
		if value, ok := values[key]; ok && value != nil {
			return value
		}
	}
	return nil
}

// UnmarshalJSON accepts both the SDK camelCase pagination and Polar's raw
// snake_case pagination fields.
func (p *PolarPagination) UnmarshalJSON(data []byte) error {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.MaxPage = nil
	p.HasNextPage = nil
	p.TotalCount = nil
	if value := firstPresent(raw, "maxPage", "max_page"); value != nil {
		if n, ok := numberFromAny(value); ok {
			p.MaxPage = floatPtr(n)
		}
	}
	if value, ok := firstPresent(raw, "hasNextPage", "has_next_page").(bool); ok {
		p.HasNextPage = &value
	}
	if value := firstPresent(raw, "total_count", "totalCount"); value != nil {
		if n, ok := numberFromAny(value); ok {
			p.TotalCount = floatPtr(n)
		}
	}
	return nil
}
