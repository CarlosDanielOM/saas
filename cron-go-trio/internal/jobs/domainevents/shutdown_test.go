package domainevents

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/domain"
	"dimacron/internal/growth"
)

type stopDrain struct{ signal context.CancelFunc }

func (d stopDrain) Drain(context.Context, domain.Definition, domain.Runtime) (domain.DrainResult, error) {
	d.signal()
	return domain.DrainResult{}, nil
}

func TestConsumerDrainsOriginalProducer(t *testing.T) {
	for _, once := range []bool{false, true} {
		stop, signal := context.WithCancel(t.Context())
		env := &core.Env{Vars: core.MapVars{}, Clock: core.RealClock{}, Log: testLog{}}
		c := config{consumer: "stream-analytics-v1", once: once, batch: 1, grace: time.Second}
		producer := growth.New(env)
		var store drainer = stopDrain{signal}
		if once {
			store = &scriptedDrain{[]domain.DrainResult{{}}}
		}
		rt := lifecycle{}
		err := consume(stop, env, c, store, nil, &rt)
		signal()
		next := growth.New(env)
		if err != nil || producer == next {
			t.Errorf("once=%t producer still cached after exit, err=%v", once, err)
		}
		if err := next.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAnnouncementShutdownScope(t *testing.T) {
	env := &core.Env{Log: testLog{}}
	for _, id := range []string{"chat-announcements-v1", "account-health-notifications-v1", "stream-timeline-v1"} {
		if consumerCloser(env, id) == nil {
			t.Fatal("no commands drain", id)
		}
	}
	if err := consumerCloser(env, "stream-timeline-v1")(t.Context()); err != nil {
		t.Fatal("idle wake hint close", err)
	}
	if consumerCloser(env, "polar-plan-v1") != nil {
		t.Fatal("unrelated consumer acquired a producer")
	}
	stop, signal := context.WithCancel(t.Context())
	signal()
	c := config{consumer: "chat-announcements-v1", grace: time.Second}
	calls := 0
	closeConsumer(stop, env, c, func(ctx context.Context) error {
		calls++
		deadline, ok := ctx.Deadline()
		if !ok || ctx.Err() != nil || time.Until(deadline) > c.grace {
			t.Fatal("missing bounded shutdown context")
		}
		return nil
	})
	if calls != 1 {
		t.Fatal("missing commands drain")
	}
}
