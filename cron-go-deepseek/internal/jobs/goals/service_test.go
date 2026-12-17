package goals

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type fakeSettler struct {
	visited int
	err     error
	calls   int
	ctx     context.Context
}

func (f *fakeSettler) SettleGoals(ctx context.Context) (int, error) {
	f.calls++
	f.ctx = ctx
	return f.visited, f.err
}

func TestServicePassAndDelay(t *testing.T) {
	ctx := context.Background()
	settler := &fakeSettler{visited: 3}
	svc := NewService(settler, loadConfig())
	outcome, err := svc.Pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Events != 3 || outcome.Failed || settler.calls != 1 || settler.ctx != ctx {
		t.Fatalf("outcome=%#v calls=%d", outcome, settler.calls)
	}
	if got := svc.Delay(outcome, nil); got != 5*time.Second {
		t.Fatalf("delay = %v", got)
	}
	if got := svc.Delay(platform.Outcome{}, errors.New("x")); got != 5*time.Second {
		t.Fatalf("error delay = %v", got)
	}
	settler.err = errors.New("pass failed")
	if _, err := svc.Pass(ctx); err == nil || err.Error() != "pass failed" {
		t.Fatalf("pass error = %v", err)
	}
	var nilService *Service
	if _, err := nilService.Pass(ctx); err == nil {
		t.Fatal("nil service must fail")
	}
	if _, err := NewService(nil, loadConfig()).Pass(ctx); err == nil {
		t.Fatal("nil settler must fail")
	}
}
