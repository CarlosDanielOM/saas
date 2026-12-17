package chatlogretention

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"dimacron/internal/integrations/qdrant"
	"dimacron/internal/platform"
)

type fakePolar struct {
	tier  string
	err   error
	calls []string
}

func (f *fakePolar) SendAIUsage(context.Context, platform.AIUsage) (platform.Delivery, error) {
	return platform.Delivery{}, nil
}

func (f *fakePolar) FlushAIUsage(context.Context, string) (platform.Delivery, error) {
	return platform.Delivery{}, nil
}

func (f *fakePolar) RetentionTier(_ context.Context, channelID string) (string, error) {
	f.calls = append(f.calls, channelID)
	return f.tier, f.err
}

type recordingRetentionClient struct {
	facetCalls  int
	countCalls  int
	deleteCalls int
	lastFilter  *qdrant.Filter
	count       int64
}

func (r *recordingRetentionClient) Facet(_ context.Context, _ string, _ qdrant.FacetArgs) (qdrant.FacetResult, error) {
	r.facetCalls++
	return qdrant.FacetResult{}, nil
}

func (r *recordingRetentionClient) Count(_ context.Context, _ string, args qdrant.CountArgs) (qdrant.CountResult, error) {
	r.countCalls++
	r.lastFilter = args.Filter
	return qdrant.CountResult{Count: r.count}, nil
}

func (r *recordingRetentionClient) Delete(_ context.Context, _ string, args qdrant.DeleteArgs) (qdrant.DeleteResult, error) {
	r.deleteCalls++
	r.lastFilter = args.Filter
	return qdrant.DeleteResult{Status: "completed"}, nil
}

type polarStatusError struct {
	Status int
}

func (e *polarStatusError) Error() string {
	return "Polar API error"
}

func TestStoreResolveTierUsesPolarAndFailsClosed(t *testing.T) {
	polar := &fakePolar{tier: "pro"}
	st := &store{env: &platform.Env{Polar: polar}}
	tier, err := st.resolveTier(context.Background(), "chan-1", time.Time{})
	if err != nil || tier != qdrant.TierPro || len(polar.calls) != 1 || polar.calls[0] != "chan-1" {
		t.Fatalf("resolveTier = %q, %v calls=%v", tier, err, polar.calls)
	}

	providerErr := errors.New("Polar down")
	polar = &fakePolar{err: providerErr}
	st = &store{env: &platform.Env{Polar: polar}}
	if _, err := st.resolveTier(context.Background(), "chan-1", time.Time{}); !errors.Is(err, providerErr) {
		t.Fatalf("resolveTier error = %v", err)
	}

	st = &store{env: &platform.Env{}}
	if _, err := st.resolveTier(context.Background(), "chan-1", time.Time{}); err == nil {
		t.Fatal("nil Polar must fail closed")
	}
}

func TestStoreProcessChannelSkipsProviderErrorsWithoutTouchingQdrant(t *testing.T) {
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

	qdrantClient := &recordingRetentionClient{count: 1}
	polar := &fakePolar{err: errors.New("Polar down")}
	st := newStore(&platform.Env{Polar: polar}, nil, qdrantClient)
	outcome := st.ProcessChannel(context.Background(), "chan-1", now)
	if outcome.Result != nil || outcome.Skipped != "tier: Error" || outcome.RateLimited {
		t.Fatalf("outcome = %#v", outcome)
	}
	if qdrantClient.countCalls != 0 || qdrantClient.deleteCalls != 0 {
		t.Fatalf("provider error touched Qdrant: count=%d delete=%d", qdrantClient.countCalls, qdrantClient.deleteCalls)
	}

	polar = &fakePolar{err: &polarStatusError{Status: 429}}
	st = newStore(&platform.Env{Polar: polar}, nil, qdrantClient)
	outcome = st.ProcessChannel(context.Background(), "chan-1", now)
	if outcome.Result != nil || outcome.Skipped != "tier: Error 429" || !outcome.RateLimited {
		t.Fatalf("429 outcome = %#v", outcome)
	}
	if qdrantClient.countCalls != 0 || qdrantClient.deleteCalls != 0 {
		t.Fatalf("429 touched Qdrant: count=%d delete=%d", qdrantClient.countCalls, qdrantClient.deleteCalls)
	}

	polar = &fakePolar{tier: "vip"}
	st = newStore(&platform.Env{Polar: polar}, nil, qdrantClient)
	outcome = st.ProcessChannel(context.Background(), "chan-1", now)
	if outcome.Result != nil || outcome.Skipped != "tier: Error" || outcome.RateLimited {
		t.Fatalf("unknown tier outcome = %#v", outcome)
	}
	if qdrantClient.countCalls != 0 || qdrantClient.deleteCalls != 0 {
		t.Fatalf("unknown tier touched Qdrant: count=%d delete=%d", qdrantClient.countCalls, qdrantClient.deleteCalls)
	}

	// A known tier counts and deletes with the exact run-start cutoff.
	polar = &fakePolar{tier: "pro"}
	st = newStore(&platform.Env{Polar: polar}, nil, qdrantClient)
	outcome = st.ProcessChannel(context.Background(), "chan-1", now)
	if outcome.Skipped != "" || outcome.Result == nil {
		t.Fatalf("applied outcome = %#v", outcome)
	}
	wantCutoff := now.Unix() - 120*86_400
	if outcome.Result.Tier != qdrant.TierPro || outcome.Result.Cutoff != wantCutoff || outcome.Result.Deleted != 1 {
		t.Fatalf("result = %#v", outcome.Result)
	}
	if qdrantClient.countCalls != 1 || qdrantClient.deleteCalls != 1 {
		t.Fatalf("qdrant calls = %d/%d", qdrantClient.countCalls, qdrantClient.deleteCalls)
	}
	wantFilter, _ := json.Marshal(qdrant.ExpiredFilter("chan-1", wantCutoff))
	gotFilter, _ := json.Marshal(*qdrantClient.lastFilter)
	if string(wantFilter) != string(gotFilter) {
		t.Fatalf("filter = %s, want %s", gotFilter, wantFilter)
	}
}

type loggerCall struct {
	level       string
	worker      string
	message     string
	fields      map[string]any
	destination string
}

type recordingLogger struct {
	calls []loggerCall
}

func (l *recordingLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	l.calls = append(l.calls, loggerCall{
		level: level, worker: worker, message: message, fields: fields, destination: opt.Destination,
	})
	return nil
}

func TestStoreLogUsesWorkerPrefixAndConsoleDestination(t *testing.T) {
	logger := &recordingLogger{}
	st := &store{env: &platform.Env{Log: logger}}
	st.Log(context.Background(), platform.LogLevelWarn, "Chat log retention skipped channel", map[string]any{
		"channelID": "chan-1",
		"reason":    "tier: Error",
	})
	if len(logger.calls) != 1 {
		t.Fatalf("calls = %#v", logger.calls)
	}
	call := logger.calls[0]
	if call.level != "warn" || call.worker != "chat_log_retention" || call.message != "Chat log retention skipped channel" ||
		call.destination != platform.LogDestinationConsole || call.fields["channelID"] != "chan-1" || call.fields["reason"] != "tier: Error" {
		t.Fatalf("call = %#v", call)
	}
}
