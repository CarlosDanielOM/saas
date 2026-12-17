package widgetfeed

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestCloseDrainsOnceAndRejectsLateHints(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stop, cancel := context.WithCancel(t.Context())
		ctx, flush := WithPending(stop)
		cancel()
		start := time.Now()
		var calls int
		publish := func(send context.Context, topic, message string) error {
			calls++
			deadline, ok := send.Deadline()
			if !ok || deadline.Sub(start) != 2*time.Second || send.Err() != nil {
				t.Errorf("publish deadline %v, error %v", deadline, send.Err())
			}
			if topic != "widget-feed" || message != `{"channel":"猫🎉","type":"session.refresh","data":{},"timestamp":123}` {
				t.Errorf("wire %s %s", topic, message)
			}
			time.Sleep(time.Second)
			return errors.New("unavailable")
		}
		RequestRefresh(ctx, publish, "猫🎉", 123)
		if !time.Now().Equal(start) {
			t.Fatal("delivery waited on Redis")
		}
		if err := flush(t.Context()); err != nil || time.Since(start) != time.Second {
			t.Fatalf("flush %v after %v", err, time.Since(start))
		}
		RequestRefresh(ctx, publish, "late", 124)
		if err := flush(t.Context()); err != nil || calls != 1 {
			t.Fatalf("repeat flush %v, calls %d", err, calls)
		}
	})
}

func TestStuckPublishesShareOneDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		stuck := func(ctx context.Context, _, _ string) error {
			<-release
			if ctx.Err() == nil {
				t.Error("attempt left active")
			}
			return ctx.Err()
		}
		ctx, flush := WithPending(t.Context())
		start := time.Now()
		for range 3 {
			RequestRefresh(ctx, stuck, "42", 100)
		}
		if err := flush(t.Context()); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 2*time.Second {
			t.Fatalf("flush %v after %v", err, time.Since(start))
		}
		start = time.Now()
		if err := Refresh(t.Context(), stuck, "42", 100); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 2*time.Second {
			t.Fatalf("inline publish %v after %v", err, time.Since(start))
		}
	})
}
