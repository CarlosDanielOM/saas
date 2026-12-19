package growth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
)

type fakeHTTP func(*http.Request) (*http.Response, error)

func (f fakeHTTP) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestRolesAndInertSetup(t *testing.T) {
	for _, setup := range []func(context.Context, *core.Env) (core.Runtime, error){Delivery, Commercial} {
		rt, err := setup(t.Context(), &core.Env{Vars: core.MapVars{}})
		if err != nil || rt.Delay(nil) != time.Minute {
			t.Fatal("unconfigured worker touched dependencies")
		}
		if o, err := rt.Pass(t.Context()); err != nil || o.Events != 0 || o.Failed {
			t.Fatal(o, err)
		}
	}
	for _, commercial := range []bool{false, true} {
		vars := core.MapVars{"GROWTH_URL": privateURL}
		extra := "HMAC BUSINESS"
		if commercial {
			vars["GROWTH_BUSINESS_KEY"] = strings.Repeat("b", 32)
			vars["GROWTH_HMAC_KEY"] = testKey
			extra = "INGEST"
		} else {
			vars["GROWTH_INGEST_KEY"] = strings.Repeat("i", 32)
		}
		if _, _, err := credentials(vars, commercial); err != nil {
			t.Fatal(err)
		}
		for _, role := range strings.Fields(extra + " ADMIN_READ READ ERASE PREFERENCES PRODUCT SIGNALS") {
			k := "GROWTH_" + role + "_KEY"
			vars[k] = "unexpected"
			if _, _, err := credentials(vars, commercial); err == nil {
				t.Fatal("accepted role", role)
			}
			delete(vars, k)
		}
		vars["GROWTH_URL"] = "https://example.invalid"
		if _, _, err := credentials(vars, commercial); err == nil {
			t.Fatal("accepted external URL")
		}
	}
}

func TestProviderContract(t *testing.T) {
	for _, tc := range []struct {
		status           int
		body, kind, code string
	}{
		{200, `{"accepted":1,"deduplicated":1}`, "ok", ""},
		{200, `{"accepted":1,"deduplicated":0}`, "retry", "bad_ack"},
		{200, `{"accepted":2}`, "retry", "bad_ack"},
		{200, `{"accepted":"2","deduplicated":0}`, "retry", "bad_ack"},
		{200, `{"accepted":2,"deduplicated":0}!`, "retry", "bad_ack"},
		{400, "", "rejected", ""}, {413, "", "rejected", ""}, {409, "", "rejected", ""},
		{301, "", "halt", "http_301"}, {403, "", "halt", "unauthorized"}, {429, "", "retry", "http_429"},
		{503, "", "retry", "http_503"}, {408, "", "retry", "http_408"}, {0, "", "retry", "network"},
	} {
		for _, commercial := range []bool{false, true} {
			path := "/v1/events"
			if commercial {
				path = "/v1/commercial/events"
			}
			f := fakeHTTP(func(r *http.Request) (*http.Response, error) {
				if r.Method != "POST" || r.URL.String() != privateURL+path || r.Header.Get("Authorization") != "Bearer mock" || r.Header.Get("Content-Type") != "application/json" {
					t.Fatal("wrong request")
				}
				if _, ok := r.Context().Deadline(); !ok {
					t.Fatal("missing deadline")
				}
				data, err := io.ReadAll(r.Body)
				if err != nil || string(data) != `{"events":[{},{"test":"猫"}]}` {
					t.Fatal("wrong envelope")
				}
				if tc.status == 0 {
					return nil, errors.New("private provider error")
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			res := provider(f, "mock", commercial)(t.Context(), []string{"{}", `{"test":"猫"}`})
			if res.kind != tc.kind || res.code != tc.code {
				t.Fatal(tc, res)
			}
		}
	}
	batches := chunks([]string{strings.Repeat("猫", 12000), strings.Repeat("猫", 12000)}, func(s string) string { return s })
	if len(batches) != 2 {
		t.Fatal("UTF-8 byte limit")
	}
}

type fakeQueue struct {
	rows   []row
	lease  string
	writes map[string]M
	fail   bool
}

func (q *fakeQueue) claim(_ context.Context, token string, _ time.Time) ([]row, error) {
	q.lease = token
	return q.rows, nil
}

func (q *fakeQueue) settle(_ context.Context, token string, ids []string, update M) (int64, error) {
	if q.fail {
		return 0, errors.New("db down")
	}
	if token == q.lease {
		for _, id := range ids {
			q.writes[id] = update
		}
		return int64(len(ids)), nil
	}
	return 0, nil
}

func testDrain(q *fakeQueue, f sender) *drain {
	q.writes = map[string]M{}
	return &drain{store: q, now: func() time.Time { return epoch }, stopping: context.Background(), deliver: f, counts: &queueCounts{}}
}

func TestOutboxSplitsAndReplay(t *testing.T) {
	q := &fakeQueue{rows: []row{{"a", "a", 1}, {"b", "b", 1}, {"c", "c", 1}}}
	d := testDrain(q, func(_ context.Context, b []string) reply {
		if slices.Contains(b, "b") {
			return reply{kind: "rejected"}
		}
		return reply{kind: "ok", accepted: len(b)}
	})
	if err := d.run(t.Context()); err != nil || d.sent != 2 || d.rejected != 1 || d.requests != 5 || doc.String(q.writes["b"], "$set.dead") != "rejected" {
		t.Fatal(err, d, q.writes)
	}
	q.fail = true
	d = testDrain(q, func(_ context.Context, b []string) reply { return reply{kind: "ok", accepted: len(b)} })
	if err := d.run(t.Context()); err == nil || d.counts.accepted != 3 {
		t.Fatal("lost positive ACK on database failure")
	}
	q.fail = false
	d = testDrain(q, func(_ context.Context, b []string) reply {
		q.lease = "reclaimed"
		return reply{kind: "ok", duplicates: len(b)}
	})
	if err := d.run(t.Context()); err != nil || len(q.writes) != 0 || d.counts.duplicates != 3 {
		t.Fatal("changed rows under a lost lease")
	}
}

func TestOutboxRetryAndHalt(t *testing.T) {
	q := &fakeQueue{rows: []row{{"a", "a", 2}, {"b", "b", 100}}}
	d := testDrain(q, func(context.Context, []string) reply { return reply{kind: "retry"} })
	if err := d.run(t.Context()); err != nil || d.requests != 2 || d.exhausted != 1 || d.retried != 1 || doc.String(q.writes["b"], "$set.dead") != "attempts" || !doc.Time(q.writes["a"], "$set.next_at").Equal(epoch.Add(10*time.Second)) {
		t.Fatal(err, d, q.writes)
	}
	d = testDrain(q, func(_ context.Context, b []string) reply {
		if b[0] == "a" {
			return reply{kind: "retry"}
		}
		return reply{kind: "halt"}
	})
	if err := d.run(t.Context()); err != nil || !d.halted || d.deferred != 2 || d.retried != 0 || d.exhausted != 0 {
		t.Fatal(err, d)
	}
	for _, id := range []string{"a", "b"} {
		if doc.Int(q.writes[id], "$inc.attempts") != -1 || !doc.Time(q.writes[id], "$set.next_at").Equal(epoch.Add(5*time.Minute)) {
			t.Fatal("charged a halted claim")
		}
	}
}
