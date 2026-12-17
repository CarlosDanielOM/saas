package commands

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
)

// Keep the bootstrap read pending so cancellation and draining are observable.
type restoreProbe struct {
	calls   atomic.Int32
	started chan context.Context
	stopped chan struct{}
}

func (p *restoreProbe) Client(ctx context.Context, caller string) (*redis.Client, error) {
	if p.calls.Add(1) == 1 {
		p.started <- ctx
		<-ctx.Done()
		close(p.stopped)
	}
	return nil, errors.New("offline")
}

func TestRenderSpecialValidatesBeforeRestoreAndAccountLookup(t *testing.T) {
	probe := &restoreProbe{started: make(chan context.Context, 1), stopped: make(chan struct{})}
	client, err := New(&core.Env{Vars: core.MapVars{}, Clock: pausedClock{}, Redis: probe})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close(t.Context())
	lookups := 0
	client.account = func(_ context.Context, id string) (*twitch.Account, error) {
		lookups++
		if id != "42" || client.restore.worker == nil {
			t.Errorf("lookup for %q before restore started or for wrong channel", id)
		}
		return nil, nil
	}

	sc := ast.SpecialContext{ChannelID: "42", Argument: "&p2 星", Count: 7}
	bad, err := client.RenderSpecial(t.Context(), "&t &p1", sc)
	if err != nil || bad.ParsedText != "[Parser error: cannot create new &pN after &t]" ||
		bad.Count != sc.Count || bad.CountModified || len(bad.References) != 0 {
		t.Fatal(bad, err)
	}
	if lookups != 0 || client.restore.worker != nil || probe.calls.Load() != 0 {
		t.Fatal("invalid placeholders reached a provider or started restore")
	}

	// The &p2 introduced by the argument must survive a single substitution.
	out, err := client.RenderSpecial(t.Context(), "&p1 &t", sc)
	if err != nil || out.ParsedText != "&p2 星" || lookups != 1 {
		t.Fatal(out, lookups, err)
	}
}

func TestRestoreStartsAtSpecialContextAndDrainsWithLastClient(t *testing.T) {
	probe := &restoreProbe{started: make(chan context.Context, 1), stopped: make(chan struct{})}
	env := &core.Env{Vars: core.MapVars{}, Clock: pausedClock{}, Redis: probe}
	makeClient := func() *Client {
		c, err := New(env)
		if err != nil {
			t.Fatal(err)
		}
		c.account = func(context.Context, string) (*twitch.Account, error) { return nil, nil }
		t.Cleanup(func() { _ = c.Close(context.Background()) })
		return c
	}
	a, b := makeClient(), makeClient()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	deps, err := a.SpecialDeps(ctx, "42", "")
	if err != nil {
		t.Fatal(err)
	}
	sc := ast.SpecialContext{ChannelID: "42", LiteralArguments: true}
	if _, err := a.Engine.Render(ctx, "ordinary", ast.NewExecutionContext()); err != nil {
		t.Fatal(err)
	}
	if out, err := a.RenderSpecial(ctx, "&t &p1", sc); err != nil || out.ParsedText != "[Parser error: cannot create new &pN after &t]" {
		t.Fatal(out, err)
	}
	if a.restore == nil || a.restore != b.restore || a.restore.worker != nil || probe.calls.Load() != 0 {
		t.Fatal("construction, plain render or bad placeholders started a restore worker")
	}
	// The roulette path passes SpecialDeps straight to the engine.
	render, endRender := context.WithCancel(ctx)
	out, err := a.Engine.RenderSpecial(render, "星", sc, deps)
	endRender()
	if err != nil || out.ParsedText != "星" {
		t.Fatal(out, err)
	}
	var workerCtx context.Context
	select {
	case workerCtx = <-probe.started:
	case <-ctx.Done():
		t.Fatal("no immediate bootstrap read")
	}
	worker := a.restore.worker
	if _, err := b.RenderSpecial(ctx, "again", sc); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(ctx); err != nil || workerCtx.Err() != nil || worker != b.restore.worker {
		t.Fatal("first client interrupted the process worker", err)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-probe.stopped:
	default:
		t.Fatal("close returned before bootstrap drained")
	}
	deps.OnSpecial(ctx)
	if probe.calls.Load() != 1 || workerCtx.Err() == nil || a.restore != nil || b.restore != nil {
		t.Fatal("unexpected repeat bootstrap or leaked worker")
	}
}

func TestRestoreDryRunSkipsProviders(t *testing.T) {
	client, err := New(&core.Env{Args: []string{"--dry-run"}, Clock: pausedClock{}, Vars: core.MapVars{}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close(t.Context())
	client.account = func(context.Context, string) (*twitch.Account, error) {
		t.Fatal("dry render reached account lookup")
		return nil, nil
	}
	if _, err := client.RenderSpecial(t.Context(), "hello", ast.SpecialContext{ChannelID: "42"}); !errors.Is(err, core.ErrDryRun) || client.restore != nil {
		t.Fatal("dry render armed restore", err)
	}
}
