package ttsusage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/tts"
)

type harness struct {
	core.RealClock
	now                               time.Time
	rows                              []*tts.Pending
	next                              time.Time
	message                           string
	status, lookups, flushes, removed int
	fail, queued                      bool
	events                            []billing.Usage
}

func (h *harness) Now() time.Time            { return h.now }
func (h *harness) Info(string, core.Fields)  {}
func (h *harness) Warn(string, core.Fields)  {}
func (h *harness) Error(string, core.Fields) {}
func (h *harness) Do(*http.Request) (*http.Response, error) {
	h.lookups++
	return &http.Response{StatusCode: h.status, Body: io.NopCloser(strings.NewReader(`{"data":{"total_cost":0.00008}}`))}, nil
}
func (h *harness) claim(_ context.Context, now time.Time) (*tts.Pending, error) {
	for _, r := range h.rows {
		if !r.NextAttemptAt.After(now) {
			r.NextAttemptAt = now.Add(2 * time.Minute)
			r.Attempts++
			return r, nil
		}
	}
	return nil, nil
}
func (h *harness) retry(_ context.Context, r *tts.Pending, at time.Time, msg string, queued bool) error {
	h.next, h.message = at, msg
	r.NextAttemptAt, r.Queued = at, queued
	return nil
}
func (h *harness) remove(_ context.Context, r *tts.Pending) error { h.removed++; return nil }
func (h *harness) Flush(context.Context, string) error {
	h.flushes++
	if h.fail {
		return errors.New("down")
	}
	return nil
}
func (h *harness) Ingest(_ context.Context, u billing.Usage) (billing.Result, error) {
	h.events = append(h.events, u)
	if h.fail {
		return billing.Result{Queued: h.queued}, errors.New("down")
	}
	return billing.Result{}, nil
}

func (h *harness) run(t *testing.T) core.Outcome {
	t.Helper()
	w := worker{&core.Env{Clock: h, HTTP: h, Log: h, Vars: core.MapVars{"OPENROUTER_API_KEY": "test"}}, h, h, t.Context()}
	out, err := w.pass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestProviderRetriesAndFallback(t *testing.T) {
	now := time.Now()
	h := &harness{now: now, status: 404, rows: []*tts.Pending{{OccurredAt: now.Add(-40 * time.Second), Provider: "fish", Backend: "fish-audio/drama-3", Bytes: 41, Credits: 48, Characters: 32, EntryID: "same"}}}
	if out := h.run(t); out.Events != 1 || out.Failed || h.next.Sub(now) != 20*time.Second || h.message != "" {
		t.Fatal("not ready", out)
	}
	h.status, h.now = 502, h.next
	if out := h.run(t); !out.Failed || h.next.Sub(h.now) != 20*time.Second || h.message == "" || len(h.events) != 0 {
		t.Fatal("failed", out)
	}
	h.now = h.rows[0].OccurredAt.Add(15 * time.Minute)
	h.fail = true
	if out := h.run(t); !out.Failed || h.next.Sub(h.now) != time.Minute || h.rows[0].Queued || h.removed != 0 {
		t.Fatal("unqueued", out)
	}
	h.fail, h.now = false, h.next
	if out := h.run(t); out.Failed || h.removed != 1 || len(h.events) != 2 {
		t.Fatal("retry", out)
	}
	for _, u := range h.events {
		if u.Cost != .00041 || *u.Credits != 48 || *u.Characters != 32 || u.ExternalID != "same" {
			t.Fatal(u)
		}
	}
}

func TestDurableRetryOnlyFlushes(t *testing.T) {
	h := &harness{status: 200, now: time.Now(), rows: []*tts.Pending{{Credits: 48, EntryID: "original"}}, fail: true, queued: true}
	if out := h.run(t); !out.Failed || !h.rows[0].Queued || h.events[0].Cost != .00008 || *h.events[0].Credits != 48 {
		t.Fatal(out)
	}
	h.now = h.next
	if out := h.run(t); !out.Failed || h.next.Sub(h.now) != time.Minute || h.removed != 0 {
		t.Fatal(out)
	}
	h.now, h.fail = h.next, false
	if out := h.run(t); out.Failed || h.removed != 1 || h.lookups != 1 || h.flushes != 2 || len(h.events) != 1 {
		t.Fatal(out)
	}
}

func TestBatchPacing(t *testing.T) {
	h := &harness{status: 200, now: time.Now()}
	for range 26 {
		h.rows = append(h.rows, &tts.Pending{EntryID: "fixed"})
	}
	first := h.run(t)
	second := h.run(t)
	if first.Events != 25 || delay(&first) != 0 || second.Events != 1 || delay(&second) != 5*time.Second || delay(nil) != 5*time.Second {
		t.Fatal(first, second)
	}
	first.Failed = true
	if delay(&first) != 5*time.Second {
		t.Fatal("no backoff")
	}
}
