package platform

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"
)

type aiTestSharedValue struct {
	value int
}

func TestAISharedIsPerEnvAndCreatedOnce(t *testing.T) {
	envA := &Env{}
	envB := &Env{}
	createsA := 0
	first := envA.AIShared("sample", func() any {
		createsA++
		return &aiTestSharedValue{value: createsA}
	})
	second := envA.AIShared("sample", func() any {
		createsA++
		return &aiTestSharedValue{value: createsA}
	})
	if first == nil || first != second || createsA != 1 {
		t.Fatalf("per-env shared value = %#v / %#v creates=%d", first, second, createsA)
	}
	other := envB.AIShared("sample", func() any {
		return &aiTestSharedValue{value: 2}
	})
	if other == nil || other == first {
		t.Fatalf("cross-env value leaked: %#v", other)
	}
	var nilEnv *Env
	if nilEnv.AIShared("sample", func() any { return &aiTestSharedValue{} }) != nil {
		t.Fatal("nil env returned shared state")
	}
	if envA.AIShared("", func() any { return &aiTestSharedValue{} }) != nil {
		t.Fatal("empty key returned shared state")
	}
}

func waitAIClosed(t *testing.T, env *Env) {
	t.Helper()
	for i := 0; i < 1_000_000; i++ {
		env.ai.mu.Lock()
		closed := env.ai.closed
		env.ai.mu.Unlock()
		if closed {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("CloseAI never marked the environment closed")
}

func TestAILifecycleBoundsSharesAndDrainsOnClose(t *testing.T) {
	env := &Env{}
	release := make(chan struct{})
	started := make(chan struct{}, maxAIPendingWork)
	run := func(context.Context) {
		started <- struct{}{}
		<-release
	}
	for i := 0; i < maxAIPendingWork; i++ {
		if !env.RunAIDetached(context.Background(), run) {
			t.Fatalf("RunAIDetached %d rejected below the bound", i)
		}
	}
	if env.RunAIDetached(context.Background(), run) {
		t.Fatal("RunAIDetached passed the per-env bound")
	}
	if env.StartAIBackground(func(context.Context) {}) {
		t.Fatal("StartAIBackground passed the per-env bound")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("detached work did not start")
	}

	closeDone := make(chan error, 1)
	closeStarted := make(chan struct{})
	go func() {
		close(closeStarted)
		closeDone <- env.CloseAI(context.Background())
	}()
	<-closeStarted
	waitAIClosed(t, env)
	select {
	case err := <-closeDone:
		t.Fatalf("CloseAI returned before pending work drained: %v", err)
	default:
	}
	close(release)
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("CloseAI error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CloseAI did not return after work drained")
	}
	if env.RunAIDetached(context.Background(), func(context.Context) {}) {
		t.Fatal("closed env accepted detached work")
	}
	if env.StartAIBackground(func(context.Context) {}) {
		t.Fatal("closed env accepted background work")
	}
}

func TestAIBackgroundCancelsOnCloseAndDetachedWorkHonorsDeadline(t *testing.T) {
	env := &Env{}
	started := make(chan struct{})
	canceled := make(chan error, 1)
	if !env.StartAIBackground(func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		canceled <- ctx.Err()
	}) {
		t.Fatal("background work rejected")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("background work did not start")
	}
	if err := env.CloseAI(context.Background()); err != nil {
		t.Fatalf("CloseAI background error = %v", err)
	}
	select {
	case err := <-canceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("background ctx error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("background work was not cancelled by CloseAI")
	}

	detachedEnv := &Env{}
	detachedStarted := make(chan struct{})
	detachedCanceled := make(chan error, 1)
	if !detachedEnv.RunAIDetached(context.Background(), func(ctx context.Context) {
		close(detachedStarted)
		<-ctx.Done()
		detachedCanceled <- ctx.Err()
	}) {
		t.Fatal("detached work rejected")
	}
	select {
	case <-detachedStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("detached work did not start")
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := detachedEnv.CloseAI(canceledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("CloseAI deadline error = %v, want context.Canceled", err)
	}
	select {
	case err := <-detachedCanceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("detached ctx error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("detached work did not receive the cleanup cancellation")
	}
	if err := detachedEnv.CloseAI(context.Background()); err != nil {
		t.Fatalf("second CloseAI error = %v", err)
	}
}

func TestEnvCloseJoinsAIWork(t *testing.T) {
	env := &Env{}
	started := make(chan struct{})
	release := make(chan struct{})
	if !env.RunAIDetached(context.Background(), func(context.Context) {
		close(started)
		<-release
	}) {
		t.Fatal("detached work rejected")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("detached work did not start")
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- env.Close(context.Background()) }()
	waitAIClosed(t, env)
	select {
	case err := <-closeDone:
		t.Fatalf("Env.Close returned before AI work drained: %v", err)
	default:
	}
	close(release)
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Env.Close error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Env.Close did not return after AI work drained")
	}
}
