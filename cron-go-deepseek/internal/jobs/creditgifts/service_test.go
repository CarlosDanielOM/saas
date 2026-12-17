package creditgifts

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeProcessor struct {
	claimed bool
	err     error
	calls   int
}

func (f *fakeProcessor) ProcessCreditGift(context.Context) (bool, error) {
	f.calls++
	return f.claimed, f.err
}

type fakeErrorLogger struct {
	message string
	fields  map[string]any
	calls   int
}

func (f *fakeErrorLogger) LogError(_ context.Context, message string, fields map[string]any) {
	f.calls++
	f.message = message
	f.fields = fields
}

func TestPassProcessesClaimedGiftAndReturnsEvent(t *testing.T) {
	proc := &fakeProcessor{claimed: true}
	logger := &fakeErrorLogger{}
	svc := NewService(proc, logger)
	outcome, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass error: %v", err)
	}
	if outcome.Events != 1 || outcome.Failed {
		t.Fatalf("outcome = %+v, want one successful event", outcome)
	}
	if proc.calls != 1 || logger.calls != 0 {
		t.Fatalf("calls proc=%d logger=%d", proc.calls, logger.calls)
	}
	if got := svc.Delay(outcome, nil); got != time.Second {
		t.Fatalf("Delay = %s, want 1s", got)
	}
}

func TestPassCatchesTickErrorAndLogsForRetry(t *testing.T) {
	proc := &fakeProcessor{err: errors.New("Gift provider request failed (503)")}
	logger := &fakeErrorLogger{}
	svc := NewService(proc, logger)
	outcome, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass should catch tick error, got %v", err)
	}
	if outcome.Events != 0 || outcome.Failed {
		t.Fatalf("outcome = %+v, want handled zero outcome", outcome)
	}
	if logger.calls != 1 || logger.message != "Credit gift worker failed:" {
		t.Fatalf("logger = %+v", logger)
	}
	if logger.fields["error"] != "Gift provider request failed (503)" {
		t.Fatalf("logged fields = %+v", logger.fields)
	}
	if got := svc.Delay(outcome, nil); got != time.Second {
		t.Fatalf("Delay after error = %s, want 1s", got)
	}
}

func TestPassIdleStillDelaysOneSecond(t *testing.T) {
	proc := &fakeProcessor{claimed: false}
	svc := NewService(proc)
	outcome, err := svc.Pass(context.Background())
	if err != nil || outcome.Events != 0 || outcome.Failed || outcome.Ready || len(outcome.Phases) != 0 {
		t.Fatalf("idle Pass = %+v, %v", outcome, err)
	}
	if got := svc.Delay(outcome, nil); got != time.Second {
		t.Fatalf("idle Delay = %s, want 1s", got)
	}
}
