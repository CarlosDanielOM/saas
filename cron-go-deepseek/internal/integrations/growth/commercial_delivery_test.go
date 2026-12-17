package growth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/platform"
)

func commercialTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newCommercialTestDelivery(t *testing.T, doer platform.Doer) commercialDeliveryFunc {
	t.Helper()
	deliver, err := commercialNewDelivery(commercialDeliveryConfig{
		URL:         "http://dima-growth:3212",
		BusinessKey: strings.Repeat("b", 40),
		TimeoutMs:   5_000,
		Doer:        doer,
	})
	if err != nil {
		t.Fatal(err)
	}
	return deliver
}

func TestCommercialDeliveryConfigValidation(t *testing.T) {
	doer := platform.DoerFunc(func(*http.Request) (*http.Response, error) { return nil, nil })
	invalid := []commercialDeliveryConfig{
		{URL: "not a url", BusinessKey: strings.Repeat("b", 40), Doer: doer},
		{URL: "http://user:pw@dima-growth:3212", BusinessKey: strings.Repeat("b", 40), Doer: doer},
		{URL: "http://dima-growth:3212/?a=1", BusinessKey: strings.Repeat("b", 40), Doer: doer},
		{URL: "http://dima-growth:3212/#x", BusinessKey: strings.Repeat("b", 40), Doer: doer},
		{URL: "ftp://dima-growth:3212", BusinessKey: strings.Repeat("b", 40), Doer: doer},
		{URL: "http://dima-growth:3212", BusinessKey: "short", Doer: doer},
		{URL: "http://dima-growth:3212", BusinessKey: strings.Repeat("b", 40)},
	}
	for i, config := range invalid {
		if _, err := commercialNewDelivery(config); err == nil {
			t.Fatalf("case %d: expected config error", i)
		}
	}
	endpoint, err := commercialEventsEndpoint("http://dima-growth:3212/base/")
	if err != nil || endpoint != "http://dima-growth:3212/base/v1/commercial/events" {
		t.Fatalf("endpoint=%q err=%v", endpoint, err)
	}
}

func TestCommercialDeliveryRequestAndPositiveAck(t *testing.T) {
	var seen *http.Request
	var seenBody string
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		seen = req
		body, _ := io.ReadAll(req.Body)
		seenBody = string(body)
		return commercialTestResponse(200, `{"accepted":1,"deduplicated":1}`), nil
	})
	deliver := newCommercialTestDelivery(t, doer)
	outcome, err := deliver(context.Background(), []string{`{"a":1}`, `{"b":2}`})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Kind != commercialOutcomeOK || outcome.Accepted != 1 || outcome.Deduplicated != 1 {
		t.Fatalf("outcome=%+v", outcome)
	}
	if seen == nil || seen.URL.String() != "http://dima-growth:3212/v1/commercial/events" || seen.Method != http.MethodPost {
		t.Fatalf("request=%v", seen)
	}
	if seen.Header.Get("authorization") != "Bearer "+strings.Repeat("b", 40) || seen.Header.Get("content-type") != "application/json" {
		t.Fatalf("headers=%v", seen.Header)
	}
	if seenBody != `{"events":[{"a":1},{"b":2}]}` {
		t.Fatalf("body=%q", seenBody)
	}
	// Empty batches never issue a request.
	called := false
	emptyDeliver := newCommercialTestDelivery(t, platform.DoerFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return commercialTestResponse(200, `{}`), nil
	}))
	outcome, err = emptyDeliver(context.Background(), nil)
	if err != nil || outcome.Kind != commercialOutcomeOK || called {
		t.Fatalf("empty outcome=%+v err=%v called=%v", outcome, err, called)
	}
}

func TestCommercialDeliveryStatusOutcomes(t *testing.T) {
	bodyFor := func(status int) string {
		if status == 200 {
			return `{"accepted":0,"deduplicated":0}`
		}
		return "x"
	}
	cases := []struct {
		status   int
		kind     string
		code     string
		rejected bool
	}{
		{200, commercialOutcomeRetry, "bad_ack", false},
		{400, commercialOutcomeRejected, "", true},
		{409, commercialOutcomeRejected, "", true},
		{413, commercialOutcomeRejected, "", true},
		{408, commercialOutcomeRetry, "http_408", false},
		{429, commercialOutcomeRetry, "http_429", false},
		{500, commercialOutcomeRetry, "http_500", false},
		{503, commercialOutcomeRetry, "http_503", false},
		{401, commercialOutcomeHalt, "unauthorized", false},
		{403, commercialOutcomeHalt, "unauthorized", false},
		{404, commercialOutcomeHalt, "http_404", false},
		{302, commercialOutcomeHalt, "http_302", false},
	}
	for _, tc := range cases {
		status := tc.status
		deliver := newCommercialTestDelivery(t, platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
			status := status
			return commercialTestResponse(status, bodyFor(status)), nil
		}))
		outcome, err := deliver(context.Background(), []string{`{}`})
		if err != nil {
			t.Fatal(err)
		}
		if outcome.Kind != tc.kind || outcome.Code != tc.code || (outcome.Status == 0) != !tc.rejected {
			t.Fatalf("status %d: outcome=%+v want kind=%s code=%s", tc.status, outcome, tc.kind, tc.code)
		}
		if tc.rejected && outcome.Status != tc.status {
			t.Fatalf("status %d: rejected status=%d", tc.status, outcome.Status)
		}
	}
	badBodies := []string{"not json", "{}", `{"accepted":1,"deduplicated":1}`, `{"accepted":-1,"deduplicated":2}`, `{"accepted":1,"deduplicated":0} trailing`, `{"accepted":"1","deduplicated":0}`}
	for _, body := range badBodies {
		deliver := newCommercialTestDelivery(t, platform.DoerFunc(func(*http.Request) (*http.Response, error) {
			return commercialTestResponse(200, body), nil
		}))
		outcome, _ := deliver(context.Background(), []string{`{}`})
		if outcome.Kind != commercialOutcomeRetry || outcome.Code != "bad_ack" {
			t.Fatalf("bad ack %q -> %+v", body, outcome)
		}
	}
	nilResponse := newCommercialTestDelivery(t, platform.DoerFunc(func(*http.Request) (*http.Response, error) {
		return nil, nil
	}))
	outcome, _ := nilResponse(context.Background(), []string{`{}`})
	if outcome.Kind != commercialOutcomeRetry || outcome.Code != "network" {
		t.Fatalf("nil response -> %+v", outcome)
	}
	timeout := newCommercialTestDelivery(t, platform.DoerFunc(func(*http.Request) (*http.Response, error) {
		return nil, context.DeadlineExceeded
	}))
	outcome, _ = timeout(context.Background(), []string{`{}`})
	if outcome.Kind != commercialOutcomeRetry || outcome.Code != "timeout" {
		t.Fatalf("timeout -> %+v", outcome)
	}
	network := newCommercialTestDelivery(t, platform.DoerFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("boom")
	}))
	outcome, _ = network(context.Background(), []string{`{}`})
	if outcome.Kind != commercialOutcomeRetry || outcome.Code != "network" {
		t.Fatalf("network -> %+v", outcome)
	}
}
