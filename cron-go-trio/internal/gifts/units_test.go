package gifts

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/domain"
	"dimacron/internal/polar"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func event(payload bson.M) domain.Event {
	return domain.Event{ID: bson.NewObjectID(), EventKey: "e", Source: polar.Source, SourceEventID: "e", Type: "billing.order.paid",
		Topic: "domain", SchemaVersion: 1, Subject: bson.M{"provider": "polar", "kind": "customer", "id": buyerCust},
		Payload: payload, Metadata: bson.M{"originalEventType": "order.paid"}}
}

func value(t *testing.T, raw string) polar.Value {
	t.Helper()
	var v polar.Value
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestFormatNumberMatchesIntl(t *testing.T) {
	cases := []struct {
		n    float64
		lang string
		want string
	}{
		{40000, "en", "40,000"}, {550000, "es", "550.000"}, {4000, "es", "4000"}, {4000, "en", "4,000"},
		{1234567.5, "en", "1,234,567.5"}, {0.0625, "en", "0.063"}, {1234.5675, "es", "1234,568"}, {1.0005, "en", "1.001"}, {-2.0005, "en", "-2.001"},
		{0.0001, "en", "0"}, {-0.0001, "en", "-0"}, {999.9996, "en", "1,000"},
	}
	for _, c := range cases {
		if got := FormatNumber(c.n, c.lang); got != c.want {
			t.Errorf("FormatNumber(%v, %s) = %q, want %q", c.n, c.lang, got, c.want)
		}
	}
	g := &Gift{BuyerLogin: "ab@cd", RecipientLogin: strings.Repeat("x", 30), Credits: 250000}
	if got := Announcement(g, "en"); got != "🎁 @abcd gifted 250,000 permanent AI credits to @"+strings.Repeat("x", 25)+". The credits are ready to use. Thank you!" {
		t.Errorf("Announcement = %q", got)
	}
}

func TestValidatePairRejectsUnsafeCatalog(t *testing.T) {
	paid := `{"id":"` + product + `","prices":[{"type":"one_time","amount_type":"fixed","price_amount":499,"price_currency":"usd"}],"benefits":[]}`
	free := func(units string, extra string) string {
		return `{"id":"` + fulfilment + `"` + extra + `,"prices":[{"type":"one_time","amount_type":"fixed","price_amount":0,"price_currency":"usd"}],"benefits":[{"id":"b","type":"meter_credit","properties":{"meter_id":"` + billing.MeterID + `","units":` + units + `,"rollover":true}}]}`
	}
	if info, err := ValidatePair(value(t, paid), value(t, free("40000", ""))); err != nil || info.Offer.Name != "Gift credits" || info.BenefitID != "b" {
		t.Fatalf("valid pair: %+v %v", info, err)
	}
	if _, err := ValidatePair(value(t, paid), value(t, free("40001", ""))); err != errNotPermanent {
		t.Fatalf("wrong units err = %v", err)
	}
	if _, err := ValidatePair(value(t, paid), value(t, free("40000", `,"visibility":"draft"`))); err != errUnavailable {
		t.Fatalf("draft err = %v", err)
	}
	if _, err := ValidatePair(value(t, free("40000", "")), value(t, paid)); err != errUnavailable {
		t.Fatal("swapped pair accepted")
	}
	fractional := strings.Replace(paid, "499", "4.5", 1)
	if _, err := ValidatePair(value(t, fractional), value(t, free("40000", ""))); err != errPricesInvalid {
		t.Fatalf("fractional price err = %v", err)
	}
}

func TestLookupsAreBoundedAndStrict(t *testing.T) {
	ctx := context.Background()
	p := newProvider()
	route := func(n string) string {
		return "GET /v1/checkouts/?product_id=p&external_customer_id=u&limit=100&page=" + n + "&sorting=-created_at"
	}
	p.set(route("1"), map[string]any{"items": []any{map[string]any{"id": "a", "metadata": map[string]any{"gift_id": "g"}}}, "pagination": map[string]any{"max_page": 2}})
	p.set(route("2"), map[string]any{"items": []any{map[string]any{"id": "b", "metadata": map[string]any{"gift_id": "g"}}}, "pagination": map[string]any{"max_page": 2}})
	if _, err := RecoverCheckout(ctx, p, "g", "p", "u"); err == nil || err.Error() != "Multiple gift checkouts require support" {
		t.Fatalf("ambiguous recovery err = %v", err)
	}
	for _, n := range []string{"1", "2", "3", "4", "5"} {
		p.set(route(n), map[string]any{"items": []any{}, "pagination": map[string]any{}})
	}
	if _, err := RecoverCheckout(ctx, p, "g", "p", "u"); err == nil || err.Error() != "Gift checkout recovery requires support" {
		t.Fatalf("unbounded recovery err = %v", err)
	}
	p.set("GET /v1/orders/?checkout_id=c&limit=2", map[string]any{"items": []any{map[string]any{}, map[string]any{}}})
	if _, err := CheckoutOrder(ctx, p, "c"); err == nil {
		t.Fatal("two orders for one checkout accepted")
	}
	grants := "GET /v1/benefit-grants/?customer_id=cu&limit=100&page=1&sorting=-created_at"
	base := map[string]any{"order_id": "o", "customer_id": "cu", "benefit_id": "b", "is_granted": true, "granted_at": "2026-06-01T00:00:00Z",
		"benefit": map[string]any{"id": "b", "type": "meter_credit", "properties": map[string]any{}}}
	p.set(grants, map[string]any{"items": []any{base}, "pagination": map[string]any{"max_page": 1}})
	if _, err := CreditGrant(ctx, p, "o", "cu", "b", 40000); err == nil || err.Error() != "Gift grant permanent credit confirmation is missing" {
		t.Fatalf("unconfirmed grant err = %v", err)
	}
	base["is_revoked"] = true
	p.set(grants, map[string]any{"items": []any{base}, "pagination": map[string]any{"max_page": 1}})
	if _, err := CreditGrant(ctx, p, "o", "cu", "b", 40000); err == nil || err.Error() != "Gift credit grant was revoked" {
		t.Fatalf("revoked grant err = %v", err)
	}
	p.errs["GET /v1/orders/?checkout_id=x&limit=2"] = errInterrupted
	if _, err := CheckoutOrder(ctx, p, "x"); err != errInterrupted {
		t.Fatal("provider failure swallowed")
	}
}

func TestCheckoutClosedUnpaid(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	cases := map[string]bool{
		`{"status":"expired"}`:                                       true,
		`{"status":"open","expires_at":"2026-06-01T10:59:59Z"}`:      true,
		`{"status":"failed","expires_at":"2026-06-01T11:00:01Z"}`:    false,
		`{"status":"confirmed","expires_at":"2026-05-01T00:00:00Z"}`: false,
		`{"status":"open","expires_at":null}`:                        false,
	}
	for raw, want := range cases {
		if got := CheckoutClosedUnpaid(value(t, raw), now); got != want {
			t.Errorf("%s = %v", raw, got)
		}
	}
}

func TestCustomerPayloadOmitsUndefinedEmail(t *testing.T) {
	u := userDoc(t, bson.M{"_id": bson.NewObjectID(), "polar_sh_customer_id": recipCust, "name": "Ana 🎨"})
	o, err := CustomerPayload(u)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := polar.Stringify(o)
	if strings.Contains(string(raw), "customer_email") || !strings.Contains(string(raw), `"customer_name":"Ana 🎨"`) {
		t.Fatalf("payload = %s", raw)
	}
	u.CustomerID = "cus_legacy"
	var re *RequestError
	if _, err := CustomerPayload(u); !errors.As(err, &re) || re.Status != 409 {
		t.Fatalf("unlinked customer err = %v", err)
	}
}

type fakeHTTP struct {
	status int
	body   string
	err    error
	req    *http.Request
}

func (f *fakeHTTP) Do(r *http.Request) (*http.Response, error) {
	f.req = r
	if f.err != nil {
		return nil, f.err
	}
	return &http.Response{StatusCode: f.status, Body: io.NopCloser(strings.NewReader(f.body)), Header: http.Header{}, Request: r}, nil
}

func TestHTTPProviderContract(t *testing.T) {
	h := &fakeHTTP{status: 200, body: `{"ok":true}`}
	env := &core.Env{Vars: core.MapVars{"POLARSH_OAT": "tok", "POLARSH_API_BASE_URL": "https://polar.test/"}, HTTP: h}
	v, err := NewProvider(env).Request(context.Background(), http.MethodPost, "/v1/checkouts/", "gift-fulfillment:x", []byte(`{}`))
	if err != nil || !v.Get("ok").IsTrue() {
		t.Fatalf("v = %v, %v", v, err)
	}
	if h.req.URL.String() != "https://polar.test/v1/checkouts/" || h.req.Header.Get("Authorization") != "Bearer tok" ||
		h.req.Header.Get("Idempotency-Key") != "gift-fulfillment:x" || h.req.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("request = %v %v", h.req.URL, h.req.Header)
	}
	if _, ok := h.req.Context().Deadline(); !ok {
		t.Fatal("request has no deadline")
	}
	for _, c := range []struct {
		h    *fakeHTTP
		want string
	}{
		{&fakeHTTP{status: 302}, "Gift provider connection interrupted"},
		{&fakeHTTP{status: 500, body: "token=secret detail"}, "Gift provider request failed (500)"},
		{&fakeHTTP{status: 200, body: "{"}, "Gift provider returned invalid JSON"},
		{&fakeHTTP{err: errors.New("dial tcp: secret host")}, "Gift provider connection interrupted"},
	} {
		env.HTTP = c.h
		if _, err := NewProvider(env).Request(context.Background(), http.MethodGet, "/v1/orders/o", "", nil); err == nil || err.Error() != c.want {
			t.Errorf("err = %v, want %s", err, c.want)
		}
	}
	env.Vars = core.MapVars{"POLARSH_ENVIRONMENT": "sandbox"}
	if _, err := NewProvider(env).Request(context.Background(), http.MethodGet, "/v1/x", "", nil); err != errNotConfigured {
		t.Fatal("missing token not refused")
	}
	h = &fakeHTTP{status: 200, body: `{}`}
	env.Vars, env.HTTP = core.MapVars{"POLARSH_OAT": "t", "POLARSH_ENVIRONMENT": "sandbox"}, h
	_, _ = NewProvider(env).Request(context.Background(), http.MethodGet, "/v1/x", "", nil)
	if h.req.URL.Host != "sandbox-api.polar.sh" {
		t.Fatalf("sandbox host = %s", h.req.URL.Host)
	}
}

func TestRefreshPinsRecipientAndReadsMeter(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	g := paidGift(now)
	g.RecipientCustomerID = recipCust
	w := newWorld(t, g)
	cache := &delCache{}
	var read []string
	refresh := NewRefresh(w.store, cache, func(_ context.Context, u billing.User, channel string) error {
		read = append(read, u.CustomerID+"|"+channel)
		return nil
	})
	if err := refresh(context.Background(), g); err != nil {
		t.Fatal(err)
	}
	if len(cache.keys) != 1 || cache.keys[0] != "twitch:200:ai:credits" || len(read) != 1 || read[0] != recipCust+"|200" {
		t.Fatalf("cache %v read %v", cache.keys, read)
	}
	w.recipient.CustomerID = "33333333-3333-4333-8333-333333333333"
	w.store.users[g.RecipientID] = w.recipient
	if err := refresh(context.Background(), g); err == nil || err.Error() != "Gift recipient customer mapping changed" {
		t.Fatalf("relinked recipient err = %v", err)
	}
}

type delCache struct{ keys []string }

func (d *delCache) Eval(context.Context, string, []string, ...string) (int64, error) {
	return 0, errors.New("unused")
}
func (d *delCache) Del(_ context.Context, keys ...string) error {
	d.keys = append(d.keys, keys...)
	return nil
}
