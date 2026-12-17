package semanticmoderation

import (
	"bytes"
	"context"
	"testing"
	"time"

	"dimacron/internal/core"
)

type blockedTasks struct {
	started chan string
	release chan struct{}
}

func (w blockedTasks) Maintain(context.Context) error { w.started <- "maintain"; return nil }
func (w blockedTasks) NextDecision(context.Context) error {
	w.started <- "review"
	<-w.release
	return nil
}
func (w blockedTasks) NextVariation(context.Context) error {
	w.started <- "variation"
	<-w.release
	return nil
}

func TestOnceRunsIndependentSlotsAndWaitsForThem(t *testing.T) {
	work := blockedTasks{make(chan string, 10), make(chan struct{})}
	env := &core.Env{Args: []string{"--once"}, Clock: core.RealClock{}}
	done := make(chan error, 1)
	go func() { done <- loop(t.Context(), env, work) }()
	counts := map[string]int{}
	for i := range 6 {
		select {
		case task := <-work.started:
			counts[task]++
			if i == 0 && task != "maintain" {
				t.Error("maintenance must run first")
			}
		case <-time.After(2 * time.Second):
			close(work.release)
			t.Fatal("slots stalled", counts)
		}
	}
	if counts["review"] != 4 || counts["variation"] != 1 || counts["maintain"] != 1 {
		t.Error(counts)
	}
	select {
	case <-done:
		close(work.release)
		t.Fatal("did not await jobs")
	default:
	}
	close(work.release)
	select {
	case err := <-done:
		if err != nil || len(work.started) != 0 {
			t.Fatal(err, len(work.started))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("did not drain")
	}
}

func TestDryRunDoesNotConnect(t *testing.T) {
	var out bytes.Buffer
	if err := Run(t.Context(), &core.Env{Args: []string{"--dry-run"}, Stdout: &out}); err != nil || out.String() != "semantic-moderation: dry run\n" {
		t.Fatal(err, out.String())
	}
}
