package billing

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

const testCustomerID = "customer"

var (
	usageStart = time.Date(2026, 2, 28, 10, 30, 0, 15_000_000, time.UTC)
	usageEnd   = time.Date(2026, 3, 31, 10, 30, 0, 15_000_000, time.UTC)
)

func usageTestEvent(id string, credits float64, at time.Time, kind, category string) map[string]any {
	metadata := map[string]any{
		"entry_kind": kind,
		"credits":    credits,
	}
	if category != "" {
		metadata["category"] = category
	}
	return map[string]any{
		"id":          id,
		"timestamp":   at.UTC().Format("2006-01-02T15:04:05.000Z"),
		"customer_id": testCustomerID,
		"name":        "ai_usage",
		"source":      "user",
		"metadata":    metadata,
	}
}

func usageTestState(consumed float64) map[string]any {
	return map[string]any{
		"id":                   testCustomerID,
		"active_subscriptions": []any{},
		"active_meters": []any{map[string]any{
			"meter_id":       AICreditsMeterID,
			"consumed_units": consumed,
			"credited_units": 40000,
		}},
	}
}

func readUsageWithRows(t *testing.T, input FreeResetUsageInput, consumed float64, rows []map[string]any) (int64, error) {
	t.Helper()
	return ReadFreeResetUsage(context.Background(), input, func(_ context.Context, path string) (any, error) {
		if path == "/v1/customers/customer/state" {
			return usageTestState(consumed), nil
		}
		parsed, err := url.Parse("https://example.invalid" + path)
		if err != nil {
			return nil, err
		}
		query := parsed.Query()
		if query.Get("customer_id") != testCustomerID ||
			query.Get("name") != "ai_usage" ||
			query.Get("source") != "user" {
			t.Errorf("unexpected event filters: %v", query)
		}
		page := 1
		if raw := query.Get("page"); raw != "" {
			page = 0
			for _, ch := range raw {
				page = page*10 + int(ch-'0')
			}
		}
		limit := 100
		list := make([]any, 0, limit)
		for i := (page - 1) * limit; i < page*limit && i < len(rows); i++ {
			list = append(list, rows[i])
		}
		maxPage := 0
		if len(rows) > 0 {
			maxPage = (len(rows) + limit - 1) / limit
		}
		return map[string]any{
			"items":      list,
			"pagination": map[string]any{"total_count": len(rows), "max_page": maxPage},
		}, nil
	}, usageStart)
}

func TestReadFreeResetUsagePackRefill(t *testing.T) {
	input := FreeResetUsageInput{CustomerID: testCustomerID, UserID: "owner", Start: usageStart, End: usageEnd}
	used := 0.0
	for _, step := range []struct {
		spent  float64
		refill float64
	}{
		{26312, 25000}, {0, 0}, {5000, 5000}, {0, 0},
	} {
		used += step.spent
		var rows []map[string]any
		if step.spent > 0 {
			rows = []map[string]any{usageTestEvent("charge", step.spent, usageStart, "usage", "")}
		}
		grant, err := readUsageWithRows(t, input, used, rows)
		if err != nil {
			t.Fatalf("read usage: %v", err)
		}
		if float64(grant) != step.refill {
			t.Fatalf("grant = %d, want %v", grant, step.refill)
		}
		used -= float64(grant)
		if 65000-used != 63688 {
			t.Fatalf("remaining = %v, want 63688", 65000-used)
		}
	}
	grant, err := readUsageWithRows(t, input, 40000, nil)
	if err != nil || grant != 0 {
		t.Fatalf("empty usage = %d, %v; want 0", grant, err)
	}
}

func TestReadFreeResetUsageClosedWindowExactMilliseconds(t *testing.T) {
	input := FreeResetUsageInput{CustomerID: testCustomerID, UserID: "owner", Start: usageStart, End: usageEnd}
	rows := []map[string]any{
		usageTestEvent("new", 207, usageEnd, "usage", ""),
		usageTestEvent("last", 200, usageEnd.Add(-time.Millisecond), "usage", ""),
		usageTestEvent("grant", -25000, usageStart, "adjustment", ""),
		usageTestEvent("debit", 2000, usageStart, "adjustment", ""),
		usageTestEvent("first", 1300, usageStart, "usage", ""),
		usageTestEvent("old", 8000, usageStart.Add(-time.Millisecond), "usage", ""),
	}
	for _, tc := range []struct {
		consumed float64
		want     int64
	}{{5000, 1500}, {1000, 793}, {207, 0}, {-500, 0}} {
		grant, err := readUsageWithRows(t, input, tc.consumed, rows)
		if err != nil {
			t.Fatalf("consumed %v: %v", tc.consumed, err)
		}
		if grant != tc.want {
			t.Fatalf("consumed %v grant = %d, want %d", tc.consumed, grant, tc.want)
		}
	}
}

func TestReadFreeResetUsagePagesAndRejectsDuplicates(t *testing.T) {
	input := FreeResetUsageInput{CustomerID: testCustomerID, UserID: "owner", Start: usageStart, End: usageEnd}
	first := make([]map[string]any, 100)
	all := make([]map[string]any, 0, 101)
	for i := range first {
		row := usageTestEvent(string(rune('a'+i%26))+string(rune('0'+i/26)), 1, usageStart, "usage", "")
		first[i] = row
		all = append(all, row)
	}
	all = append(all, usageTestEvent("last", 333, usageStart, "usage", ""))
	grant, err := readUsageWithRows(t, input, 8000, all)
	if err != nil {
		t.Fatalf("paged usage: %v", err)
	}
	if grant != 433 {
		t.Fatalf("grant = %d, want 433", grant)
	}
	duplicated := append(append([]map[string]any{}, first...), first...)
	if _, err := readUsageWithRows(t, input, 8000, duplicated); err == nil ||
		err.Error() != "Invalid Polar usage event for Free reset" {
		t.Fatalf("duplicate pages error = %v", err)
	}
}

func TestReadFreeResetUsageNativePlansAndEmptyMeters(t *testing.T) {
	input := FreeResetUsageInput{CustomerID: testCustomerID, UserID: "owner", Start: usageStart, End: usageEnd}
	for _, productID := range []string{ProductFreeID, ProductPremiumID, ProductProID} {
		state := usageTestState(5000)
		state["active_subscriptions"] = []any{map[string]any{
			"product_id": productID, "status": "active",
		}}
		grant, err := ReadFreeResetUsage(context.Background(), input, func(_ context.Context, path string) (any, error) {
			if path == "/v1/customers/customer/state" {
				return state, nil
			}
			t.Fatalf("unexpected event read for native plan: %s", path)
			return nil, nil
		}, usageStart)
		if err != nil || grant != 0 {
			t.Fatalf("native plan %s = %d, %v; want 0", productID, grant, err)
		}
	}
	state := usageTestState(0)
	state["active_meters"] = []any{}
	grant, err := ReadFreeResetUsage(context.Background(), input, func(_ context.Context, path string) (any, error) {
		if path == "/v1/customers/customer/state" {
			return state, nil
		}
		t.Fatalf("unexpected event read for empty meter: %s", path)
		return nil, nil
	}, usageStart)
	if err != nil || grant != 0 {
		t.Fatalf("empty meters = %d, %v; want 0", grant, err)
	}
}

func TestReadFreeResetUsageRejectsInvalidProviderData(t *testing.T) {
	input := FreeResetUsageInput{CustomerID: testCustomerID, UserID: "owner", Start: usageStart, End: usageEnd}
	badStates := []any{
		nil,
		map[string]any{},
		func() map[string]any { s := usageTestState(5); s["id"] = "wrong"; return s }(),
		func() map[string]any { s := usageTestState(5); s["external_id"] = "wrong"; return s }(),
		func() map[string]any {
			s := usageTestState(5)
			s["deleted_at"] = usageEnd.Format(time.RFC3339)
			return s
		}(),
		func() map[string]any { s := usageTestState(5); delete(s, "active_subscriptions"); return s }(),
		func() map[string]any {
			s := usageTestState(5)
			s["active_meters"] = []any{map[string]any{
				"meter_id": AICreditsMeterID, "consumed_units": math.NaN(), "credited_units": 40000,
			}}
			return s
		}(),
	}
	for index, bad := range badStates {
		_, err := ReadFreeResetUsage(context.Background(), input, func(_ context.Context, _ string) (any, error) {
			return bad, nil
		}, usageStart)
		if err == nil {
			t.Fatalf("bad state %d accepted", index)
		}
	}

	badPages := []any{
		map[string]any{},
		map[string]any{"items": []any{}, "pagination": map[string]any{"total_count": 2, "max_page": 1}},
		map[string]any{
			"items": []any{func() map[string]any {
				row := usageTestEvent("x", 1, usageStart, "usage", "")
				row["customer_id"] = "wrong"
				return row
			}()},
			"pagination": map[string]any{"total_count": 1, "max_page": 1},
		},
	}
	for index, badPage := range badPages {
		_, err := ReadFreeResetUsage(context.Background(), input, func(_ context.Context, path string) (any, error) {
			if strings.HasPrefix(path, "/v1/customers/") {
				return usageTestState(10), nil
			}
			return badPage, nil
		}, usageStart)
		if err == nil {
			t.Fatalf("bad page %d accepted", index)
		}
	}

	_, err := readUsageWithRows(t, input, 100, []map[string]any{
		usageTestEvent("bad", math.NaN(), usageStart, "usage", ""),
	})
	if err == nil {
		t.Fatal("NaN credits accepted")
	}
}

func TestReadFreeResetUsageStopsAtCapWithFixedWindow(t *testing.T) {
	input := FreeResetUsageInput{CustomerID: testCustomerID, UserID: "owner", Start: usageStart, End: usageEnd}
	modifiedAt := "2026-03-31T10:31:00.002945Z"
	pages := 0
	grant, err := ReadFreeResetUsage(context.Background(), input, func(_ context.Context, path string) (any, error) {
		if strings.HasPrefix(path, "/v1/customers/") {
			state := usageTestState(80000)
			state["active_meters"] = []any{map[string]any{
				"meter_id":       AICreditsMeterID,
				"consumed_units": 80000,
				"credited_units": 0,
				"modified_at":    modifiedAt,
			}}
			return state, nil
		}
		parsed, err := url.Parse("https://example.invalid" + path)
		if err != nil {
			return nil, err
		}
		query := parsed.Query()
		if query.Get("sorting") != "-timestamp" {
			t.Fatalf("sorting = %q", query.Get("sorting"))
		}
		if query.Get("start_timestamp") != "2026-02-28T10:30:00.014Z" {
			t.Fatalf("start_timestamp = %q", query.Get("start_timestamp"))
		}
		if query.Get("end_timestamp") != "2026-03-31T10:31:00.003Z" {
			t.Fatalf("end_timestamp = %q", query.Get("end_timestamp"))
		}
		pages++
		items := make([]any, 100)
		for i := range items {
			items[i] = usageTestEvent("row-"+itoaTest(i), 300, usageStart, "usage", "")
		}
		return map[string]any{
			"items":      items,
			"pagination": map[string]any{"max_page": 140, "total_count": 14000},
		}, nil
	}, usageStart)
	if err != nil {
		t.Fatalf("cap usage: %v", err)
	}
	if grant != 25000 || pages != 1 {
		t.Fatalf("grant=%d pages=%d, want 25000/1", grant, pages)
	}
}

func TestReadFreeResetUsageAdditionalCases(t *testing.T) {
	input := FreeResetUsageInput{CustomerID: testCustomerID, UserID: "owner", Start: usageStart, End: usageEnd}
	t.Run("new period excluded even with old pack debt", func(t *testing.T) {
		for _, tc := range []struct {
			consumed float64
			rows     []map[string]any
			want     int64
		}{
			{4207, []map[string]any{usageTestEvent("new", 207, usageEnd, "usage", "")}, 0},
			{30081, []map[string]any{usageTestEvent("light", 81, usageStart, "usage", "")}, 81},
			{38306, []map[string]any{usageTestEvent("active", 18306, usageStart, "usage", "")}, 18306},
		} {
			grant, err := readUsageWithRows(t, input, tc.consumed, tc.rows)
			if err != nil || grant != tc.want {
				t.Fatalf("consumed %v = %d, %v; want %d", tc.consumed, grant, err, tc.want)
			}
		}
	})
	t.Run("past overage cannot permanently shrink free", func(t *testing.T) {
		for _, packs := range []float64{0, 40000} {
			for _, tc := range []struct {
				used, spent float64
				want        int64
			}{
				{packs + 30000, 30000, 25000},
				{packs + 5000, 0, 5000},
				{packs + 25000, 20000, 25000},
				{packs + 25000, 0, 25000},
				{packs, 0, 0},
			} {
				var rows []map[string]any
				if tc.spent > 0 {
					rows = []map[string]any{usageTestEvent("usage", tc.spent, usageStart, "usage", "")}
				}
				grant, err := ReadFreeResetUsage(context.Background(), input, func(_ context.Context, path string) (any, error) {
					if strings.HasPrefix(path, "/v1/customers/") {
						return map[string]any{
							"id": testCustomerID, "active_subscriptions": []any{},
							"active_meters": []any{map[string]any{
								"meter_id": AICreditsMeterID, "consumed_units": tc.used, "credited_units": packs,
							}},
						}, nil
					}
					var items []any
					for _, row := range rows {
						items = append(items, row)
					}
					return map[string]any{
						"items":      items,
						"pagination": map[string]any{"has_next_page": false},
					}, nil
				}, usageStart)
				if err != nil || grant != tc.want {
					t.Fatalf("packs %v used %v spent %v = %d, %v; want %d", packs, tc.used, tc.spent, grant, err, tc.want)
				}
			}
		}
	})
	t.Run("new charge offset by adjustment does not reduce prior refill twice", func(t *testing.T) {
		rows := []map[string]any{
			usageTestEvent("charge", 200, usageEnd, "usage", ""),
			usageTestEvent("refund", -200, usageEnd, "adjustment", ""),
			usageTestEvent("prior", 5000, usageStart, "usage", ""),
		}
		grant, err := readUsageWithRows(t, input, 5000, rows)
		if err != nil || grant != 5000 {
			t.Fatalf("grant = %d, %v; want 5000", grant, err)
		}
	})
	t.Run("never-modified older meter restores only shortfall without events", func(t *testing.T) {
		for _, tc := range []struct {
			used float64
			want int64
		}{{1312, 0}, {45000, 5000}} {
			state := map[string]any{
				"id": testCustomerID, "active_subscriptions": []any{},
				"active_meters": []any{map[string]any{
					"meter_id":       AICreditsMeterID,
					"consumed_units": tc.used,
					"credited_units": 40000,
					"modified_at":    nil,
					"created_at":     usageStart.Add(-time.Second).Format(time.RFC3339),
				}},
			}
			grant, err := ReadFreeResetUsage(context.Background(), input, func(_ context.Context, path string) (any, error) {
				if path != "/v1/customers/customer/state" {
					t.Fatalf("unexpected path %s", path)
				}
				return state, nil
			}, usageStart)
			if err != nil || grant != tc.want {
				t.Fatalf("used %v = %d, %v; want %d", tc.used, grant, err, tc.want)
			}
		}
	})
	t.Run("invalid window and provider failures propagate", func(t *testing.T) {
		if _, err := ReadFreeResetUsage(context.Background(), FreeResetUsageInput{
			CustomerID: "", UserID: "owner", Start: usageStart, End: usageEnd,
		}, func(context.Context, string) (any, error) { return nil, nil }, usageStart); err == nil {
			t.Fatal("empty customer ID accepted")
		}
		if _, err := ReadFreeResetUsage(context.Background(), FreeResetUsageInput{
			CustomerID: testCustomerID, UserID: "owner", Start: usageEnd, End: usageStart,
		}, func(context.Context, string) (any, error) { return nil, nil }, usageStart); err == nil {
			t.Fatal("reversed window accepted")
		}
		providerErr := errors.New("Polar API error 503: fixture outage")
		if _, err := ReadFreeResetUsage(context.Background(), input, func(context.Context, string) (any, error) {
			return nil, providerErr
		}, usageStart); !errors.Is(err, providerErr) {
			t.Fatalf("state provider error = %v", err)
		}
		calls := 0
		_, err := ReadFreeResetUsage(context.Background(), input, func(_ context.Context, path string) (any, error) {
			if strings.HasPrefix(path, "/v1/customers/") {
				return usageTestState(3000), nil
			}
			calls++
			if calls == 1 {
				items := make([]any, 100)
				for i := range items {
					items[i] = usageTestEvent("row-"+itoaTest(i), 1, usageStart, "usage", "")
				}
				return map[string]any{
					"items":      items,
					"pagination": map[string]any{"total_count": 150, "max_page": 2},
				}, nil
			}
			return nil, errors.New("Polar API error 500: page 2 outage")
		}, usageStart)
		if err == nil || !strings.Contains(err.Error(), "page 2 outage") {
			t.Fatalf("page 2 provider error = %v", err)
		}
	})
	t.Run("invalid cursor and page bound", func(t *testing.T) {
		_, err := ReadFreeResetUsage(context.Background(), input, func(_ context.Context, path string) (any, error) {
			if strings.HasPrefix(path, "/v1/customers/") {
				return usageTestState(10), nil
			}
			return map[string]any{
				"items":      []any{},
				"pagination": map[string]any{"has_next_page": true},
			}, nil
		}, usageStart)
		if err == nil || err.Error() != "Invalid Polar usage cursor for Free reset" {
			t.Fatalf("invalid cursor error = %v", err)
		}
		_, err = ReadFreeResetUsage(context.Background(), input, func(_ context.Context, path string) (any, error) {
			if strings.HasPrefix(path, "/v1/customers/") {
				return usageTestState(10), nil
			}
			return map[string]any{
				"items":      []any{usageTestEvent("one", 0, usageStart, "usage", "")},
				"pagination": map[string]any{"has_next_page": false},
			}, nil
		}, usageStart)
		if err != nil {
			t.Fatalf("valid cursor response failed: %v", err)
		}
	})
}

func TestReadFreeResetUsageRefusesMissingHistoryButAcceptsEmptyArrays(t *testing.T) {
	input := FreeResetUsageInput{CustomerID: testCustomerID, UserID: "owner", Start: usageStart, End: usageEnd}
	readWithPage := func(t *testing.T, page any) (int64, error) {
		t.Helper()
		return ReadFreeResetUsage(context.Background(), input, func(_ context.Context, path string) (any, error) {
			if strings.HasPrefix(path, "/v1/customers/") {
				return usageTestState(5000), nil
			}
			return page, nil
		}, usageStart)
	}
	for name, page := range map[string]any{
		"missing items": map[string]any{
			"pagination": map[string]any{"total_count": 0, "max_page": 0},
		},
		"null items": map[string]any{
			"items":      nil,
			"pagination": map[string]any{"total_count": 0, "max_page": 0},
		},
		"non-array items": map[string]any{
			"items":      "not-an-array",
			"pagination": map[string]any{"total_count": 0, "max_page": 0},
		},
		"missing pagination": map[string]any{
			"items": []any{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readWithPage(t, page)
			if err == nil || err.Error() != "Missing Polar usage history for Free reset" {
				t.Fatalf("error = %v", err)
			}
		})
	}
	for name, items := range map[string]any{
		"empty any slice":     []any{},
		"empty map slice":     []map[string]any{},
		"typed nil any slice": ([]any)(nil),
	} {
		t.Run(name, func(t *testing.T) {
			grant, err := readWithPage(t, map[string]any{
				"items":      items,
				"pagination": map[string]any{"total_count": 0, "max_page": 0},
			})
			if err != nil || grant != 0 {
				t.Fatalf("grant = %d, err = %v; want 0", grant, err)
			}
		})
	}
	t.Run("missing history on next page is refused", func(t *testing.T) {
		calls := 0
		_, err := ReadFreeResetUsage(context.Background(), input, func(_ context.Context, path string) (any, error) {
			if strings.HasPrefix(path, "/v1/customers/") {
				return usageTestState(5000), nil
			}
			calls++
			if calls == 1 {
				items := make([]any, 100)
				for i := range items {
					items[i] = usageTestEvent("row-"+itoaTest(i), 1, usageStart, "usage", "")
				}
				return map[string]any{
					"items":      items,
					"pagination": map[string]any{"total_count": 101, "max_page": 2},
				}, nil
			}
			return map[string]any{}, nil
		}, usageStart)
		if err == nil || err.Error() != "Missing Polar usage history for Free reset" {
			t.Fatalf("second page error = %v", err)
		}
	})
}

func itoaTest(value int) string {
	if value == 0 {
		return "0"
	}
	var digits []byte
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	return string(digits)
}

func testHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

func TestPolarClientProviderErrorsAndRequestShape(t *testing.T) {
	input := FreeResetUsageInput{CustomerID: "customer-ü", UserID: "owner", Start: usageStart, End: usageEnd}
	t.Run("503 error carries status and body", func(t *testing.T) {
		var gotURL, gotAuth, gotMethod string
		env := &platform.Env{
			Vars: platform.MapVars{"POLARSH_OAT": "token", "POLARSH_API_BASE_URL": "http://polar.test/"},
			HTTP: platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
				gotURL, gotAuth, gotMethod = req.URL.String(), req.Header.Get("Authorization"), req.Method
				return testHTTPResponse(503, "fixture outage"), nil
			}),
		}
		_, err := NewPolarClient(env).ReadFreeResetUsage(context.Background(), input, usageStart)
		var apiErr *PolarAPIError
		if !errors.As(err, &apiErr) || apiErr.Status != 503 || apiErr.Body != "fixture outage" {
			t.Fatalf("error = %v", err)
		}
		if gotMethod != http.MethodGet || gotAuth != "Bearer token" ||
			gotURL != "http://polar.test/v1/customers/customer-%C3%BC/state" {
			t.Fatalf("request = %s %s %s", gotMethod, gotURL, gotAuth)
		}
	})
	t.Run("transport error propagates", func(t *testing.T) {
		env := &platform.Env{
			Vars: platform.MapVars{"POLARSH_OAT": "token"},
			HTTP: platform.DoerFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("offline")
			}),
		}
		_, err := NewPolarClient(env).ReadFreeResetUsage(context.Background(), input, usageStart)
		if err == nil || !strings.Contains(err.Error(), "offline") {
			t.Fatalf("transport error = %v", err)
		}
	})
	t.Run("missing token fails without provider call", func(t *testing.T) {
		calls := 0
		env := &platform.Env{
			Vars: platform.MapVars{},
			HTTP: platform.DoerFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return testHTTPResponse(200, "{}"), nil
			}),
		}
		_, err := NewPolarClient(env).ReadFreeResetUsage(context.Background(), input, usageStart)
		if err == nil || err.Error() != "POLARSH_OAT is not set" || calls != 0 {
			t.Fatalf("missing token error = %v calls=%d", err, calls)
		}
	})
	t.Run("successful state read uses sandbox default and decodes JSON", func(t *testing.T) {
		var gotURL string
		env := &platform.Env{
			Vars: platform.MapVars{"POLARSH_OAT": "token", "POLARSH_ENVIRONMENT": "sandbox"},
			HTTP: platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
				gotURL = req.URL.String()
				return testHTTPResponse(200, `{"id":"customer","active_meters":[],"active_subscriptions":[]}`), nil
			}),
		}
		grant, err := NewPolarClient(env).ReadFreeResetUsage(context.Background(), FreeResetUsageInput{
			CustomerID: "customer", UserID: "owner", Start: usageStart, End: usageEnd,
		}, usageStart)
		if err != nil || grant != 0 {
			t.Fatalf("state read = %d, %v", grant, err)
		}
		const wantURL = "https://sandbox-api.polar.sh/v1/customers/customer/state"
		if gotURL != wantURL {
			t.Fatalf("url = %q, want %q", gotURL, wantURL)
		}
	})
}
