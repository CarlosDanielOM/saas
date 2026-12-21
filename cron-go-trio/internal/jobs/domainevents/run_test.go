package domainevents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/domain"
	"dimacron/internal/widgetfeed"
)

func TestDryRunConfiguration(t *testing.T) {
	for _, test := range []struct {
		args  []string
		vars  core.MapVars
		valid bool
	}{
		{[]string{"--once", "--consumer=polar-plan-v1"}, core.MapVars{"DOMAIN_EVENTS_WAKEUPS_ENABLED": "FALSE"}, true},
		{nil, core.MapVars{}, true},
		{[]string{"--consumer=bad"}, core.MapVars{}, false},
		{[]string{"--consumer=polar-plan-v1", "--consumer=polar-plan-v1"}, core.MapVars{}, false},
		{nil, core.MapVars{"DOMAIN_EVENTS_BATCH_SIZE": "501"}, false},
		{nil, core.MapVars{"DOMAIN_EVENTS_POLL_INTERVAL_MS": "250", "DOMAIN_EVENTS_OPERATION_TIMEOUT_MS": "1249"}, false},
		{nil, core.MapVars{"DOMAIN_EVENTS_LEASE_MS": "4999"}, false},
	} {
		var out bytes.Buffer
		env := &core.Env{Args: append([]string{"--dry-run"}, test.args...), Vars: test.vars, Stdout: &out}
		c, err := parse(env)
		if (err == nil) != test.valid {
			t.Fatalf("invalid parse %v %v", test, err)
		}
		if !test.valid {
			continue
		}
		if err = c.describe(env.Stdout); err != nil {
			t.Fatal(err)
		}
		var result struct {
			Config struct {
				QueueBackend  string
				MaxChildren   int
				Consumers     []struct{ Consumer string }
				Consumer      *string
				RunOnce       bool
				Wakeups       string
				LeaseSafetyMs int
			}
		}
		if err = json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		cfg := result.Config
		if cfg.QueueBackend != "valkey" || cfg.MaxChildren != 15 || len(cfg.Consumers) != 15 || cfg.LeaseSafetyMs != 10000 {
			t.Fatal(out.String())
		}
		if c.once && (!cfg.RunOnce || cfg.Consumer == nil || *cfg.Consumer != "polar-plan-v1" || cfg.Wakeups != "polling-only") {
			t.Fatal(out.String())
		}
		if !c.once && (cfg.Consumer != nil || cfg.Wakeups != "valkey-hints-with-polling") {
			t.Fatal(out.String())
		}
	}
}

func TestRegistry(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range definitions {
		if seen[d.ID] || d.Filter["source"] == nil || d.AdminReplay != (d.MaxAge == 0) {
			t.Fatal(d.ID)
		}
		seen[d.ID] = true
	}
	if len(seen) != 15 || lookup("chat-announcements-v1").Filter["metadata.durableChatHandled"] != true ||
		lookup("follow-defense-v1").Filter["metadata.durableDefenseHandled"] != true || lookup("overlay-interactions-v1").MaxAge != 24*time.Hour {
		t.Fatal("registry gate")
	}
}

func TestWatchdogNeverRevivesExpiredLease(t *testing.T) {
	now := time.Unix(1000, 0)
	c := config{execution: time.Second, operation: 5 * time.Second, safety: 100 * time.Millisecond, grace: 200 * time.Millisecond, once: true}
	newWatch := func() watchdog { return watchdog{cfg: c, deadline: now.Add(c.operation)} }
	msg := func(kind, token string, delay time.Duration) message {
		return message{Type: kind, Lease: &domain.Lease{EventKey: "名", Token: token, Until: now.Add(delay).UnixMilli()}}
	}
	w := newWatch()
	if !w.receive(msg("claimed", "secret", 2*time.Second), now) || !w.receive(msg("renewed", "secret", 5*time.Second), now.Add(900*time.Millisecond)) {
		t.Fatal("valid lifecycle rejected")
	}
	if !w.expired(now.Add(time.Second)) || w.receive(message{Type: "finished"}, now.Add(time.Second)) {
		t.Fatal("renewal extended absolute deadline")
	}
	b, _ := json.Marshal(w.details("worker", now.Add(time.Second)))
	if bytes.Contains(b, []byte("secret")) || !bytes.Contains(b, []byte("名")) {
		t.Fatal("invalid correlation fields")
	}
	w = newWatch()
	if !w.receive(msg("claimed", "a", 500*time.Millisecond), now) || w.expired(now.Add(399*time.Millisecond)) || !w.expired(now.Add(400*time.Millisecond)) {
		t.Fatal("lease safety margin")
	}
	if w.receive(msg("renewed", "a", time.Minute), now.Add(450*time.Millisecond)) {
		t.Fatal("late renewal revived lease")
	}
	if w.receive(msg("renewed", "b", time.Minute), now) || w.receive(msg("claimed", "a", time.Minute), now) {
		t.Fatal("ownership changed")
	}
	w = newWatch()
	if !w.expired(now.Add(c.operation)) {
		t.Fatal("no startup deadline")
	}
	w.shutdown = now.Add(c.grace)
	if !w.expired(w.shutdown) {
		t.Fatal("shutdown deadline missed")
	}
}

type testLog struct{}

func (testLog) Warn(string, core.Fields)  {}
func (testLog) Info(string, core.Fields)  {}
func (testLog) Error(string, core.Fields) {}

// The process exit can arrive before IPC delivery. Delay the reader's last
// frame until Wait has definitely been observed. No process is started.
func TestExitWaitsForFinalIPC(t *testing.T) {
	for _, test := range []struct {
		frame string
		exit  error
		fail  bool
	}{
		{`{"type":"drained"}`, nil, false},
		{`{"type":"drained"}`, errors.New("crash"), true},
		{"", nil, true},
	} {
		s := slot{cfg: config{operation: time.Minute, grace: time.Minute, once: true}, env: &core.Env{Clock: core.RealClock{}, Log: testLog{}}}
		conn, peer := net.Pipe()
		messages := make(chan message)
		exit := make(chan error)
		done := make(chan error, 1)
		go func() { done <- s.monitor(t.Context(), &process{conn: conn, messages: messages, exit: exit}) }()
		exit <- test.exit
		select {
		case <-done:
			t.Fatal("exit discarded pending IPC")
		default:
		}
		readMessages(strings.NewReader(test.frame), messages)
		if err := <-done; (err != nil) != test.fail {
			t.Fatalf("exit %v frame %q error %v", test.exit, test.frame, err)
		}
		peer.Close()
	}
}

type scriptedDrain struct{ batches []domain.DrainResult }

func (d *scriptedDrain) Drain(context.Context, domain.Definition, domain.Runtime) (domain.DrainResult, error) {
	if len(d.batches) == 0 {
		return domain.DrainResult{}, errors.New("Mongo unavailable")
	}
	batch := d.batches[0]
	d.batches = d.batches[1:]
	return batch, nil
}

type lifecycle []string

func (l *lifecycle) Report(kind string, _ *domain.Lease) { *l = append(*l, kind) }
func (l *lifecycle) Lost(error)                          { panic("unexpected lease loss") }
func TestOnceDrainsFullBatchesAndFailsClosed(t *testing.T) {
	env := &core.Env{Log: testLog{}}
	c := config{batch: 2, once: true, consumer: "polar-credits-v1"}
	rt := lifecycle{}
	d := &scriptedDrain{[]domain.DrainResult{{Ready: 2}, {Scanned: 2}, {Ready: 1}}}
	if err := consume(t.Context(), env, c, d, nil, &rt); err != nil || !slices.Equal(rt, lifecycle{"draining", "draining", "draining", "drained"}) {
		t.Fatal(rt, err)
	}
	rt = nil
	if err := consume(t.Context(), env, c, d, nil, &rt); err == nil || slices.Contains(rt, "drained") {
		t.Fatal("failed pass was acknowledged")
	}
}

func TestHintLatch(t *testing.T) {
	wake := make(signal, 1)
	for range 10000 {
		wake.post()
	}
	if len(wake) != 1 {
		t.Fatal("hints did not coalesce")
	}
	wake.wait(t.Context(), core.RealClock{}, time.Hour)
	if len(wake) != 0 {
		t.Fatal("hint not consumed")
	}
}

type widgetDrain struct {
	stop    context.CancelFunc
	publish widgetfeed.Publish
}

func (d widgetDrain) Drain(ctx context.Context, _ domain.Definition, _ domain.Runtime) (domain.DrainResult, error) {
	widgetfeed.RequestRefresh(context.WithoutCancel(ctx), d.publish, "42", 100)
	if d.stop != nil {
		d.stop()
	}
	return domain.DrainResult{}, nil
}

func TestConsumerDrainsGoalHintsBeforeExit(t *testing.T) {
	for _, id := range []string{"channel-goals-v1", "goal-custom-contributions-v1", "overlay-interactions-v1"} {
		t.Run(id, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				for _, once := range []bool{true, false} {
					stop, signal := context.WithCancel(t.Context())
					env := &core.Env{Log: testLog{}}
					c := config{batch: 1, consumer: id, grace: 100 * time.Millisecond, once: once}
					start := time.Now()
					sent := false
					d := widgetDrain{publish: func(ctx context.Context, _, _ string) error {
						time.Sleep(50 * time.Millisecond)
						sent = ctx.Err() == nil
						return errors.New("ambiguous response")
					}}
					if !once {
						d.stop = signal
					}
					var rt lifecycle
					err := consume(stop, env, c, d, nil, &rt)
					signal()
					if err != nil || !sent || time.Since(start) != 50*time.Millisecond || slices.Contains(rt, "drained") != once {
						t.Fatalf("once=%t: sent=%t reports=%v err=%v", once, sent, rt, err)
					}
				}
			})
		})
	}
}

func TestWidgetDrainHonorsShortConsumerGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stop, signal := context.WithCancel(t.Context())
		defer signal()
		c := config{consumer: "channel-goals-v1", batch: 1, grace: 100 * time.Millisecond}
		release := make(chan struct{})
		defer close(release)
		d := widgetDrain{stop: signal, publish: func(ctx context.Context, _, _ string) error {
			<-release // even a transport ignoring cancellation cannot hold up exit
			return ctx.Err()
		}}
		start := time.Now()
		if err := consume(stop, &core.Env{Log: testLog{}}, c, d, nil, &lifecycle{}); err != nil || time.Since(start) != c.grace {
			t.Fatalf("elapsed=%v err=%v", time.Since(start), err)
		}
	})
}
