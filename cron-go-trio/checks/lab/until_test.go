package lab

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestRunUntilScope(t *testing.T) {
	t.Setenv("SAAS_TARGET", "outside")
	never := func(context.Context) (bool, error) {
		t.Fatal("observer called outside lab")
		return false, nil
	}
	for _, name := range append(workers[:], "", "stream-memory --once") {
		s := &Suite{Name: name}
		err := s.RunUntil(t.Context(), nil, never)
		if name == "stream-memory" || name == "follow-ledger" || name == "domain-events" {
			if err == nil || !strings.Contains(err.Error(), "outside disposable lab") {
				t.Fatalf("%s bypassed guard: %v", name, err)
			}
		} else if !errors.Is(err, errConsumerScope) {
			t.Fatalf("unexpected normal mode access for %q: %v", name, err)
		}
		if s.ran.Load() {
			t.Fatal("normal mode counted as --once")
		}
	}
	for k, v := range required() {
		t.Setenv(k, v)
	}
	s := &Suite{Name: "stream-memory"}
	if err := s.RunUntil(t.Context(), nil, never); err == nil || !strings.Contains(err.Error(), "unbound") {
		t.Fatalf("missing store guard: %v", err)
	}
	if err := s.RunUntil(t.Context(), nil, nil); err == nil || !strings.Contains(err.Error(), "condition") {
		t.Fatalf("missing observer accepted: %v", err)
	}
}

// Re-execute only this test binary. Announce readiness after the signal
// disposition is installed so even a heavily delayed startup is deterministic.
func TestConsumerHelper(t *testing.T) {
	mode := os.Getenv("LAB_CONSUMER_HELPER")
	term := make(chan os.Signal, 1)
	switch mode {
	case "exit":
		os.Exit(0)
	case "ignore":
		signal.Ignore(syscall.SIGTERM)
	case "graceful", "failed":
		signal.Notify(term, syscall.SIGTERM)
	default:
		return
	}
	fmt.Print("ready")
	select {
	case <-term:
		if mode == "failed" {
			os.Exit(7)
		}
		os.Exit(0)
	case <-time.After(5 * time.Second):
		os.Exit(8)
	}
}

type consumerReady struct{ atomic.Bool }

func (r *consumerReady) Write(p []byte) (int, error) {
	r.Store(true)
	return len(p), nil
}

func TestWaitUntil(t *testing.T) {
	probeErr := errors.New("probe failed")
	for _, tc := range []struct {
		mode, scenario string
		want           error
	}{
		{"graceful", "success", nil},
		{"graceful", "error", probeErr},
		{"graceful", "panic", nil},
		{"graceful", "timeout", context.DeadlineExceeded},
		{"exit", "early", errEarlyExit},
		{"failed", "nonzero", nil},
		{"ignore", "escalation", nil},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			timeout := 3 * time.Second
			if tc.scenario == "timeout" {
				timeout = 200 * time.Millisecond
			}
			ctx, stop := context.WithTimeout(t.Context(), timeout)
			defer stop()
			cmd := workerCommand(ctx, os.Args[0], []string{"-test.run=^TestConsumerHelper$"},
				[]string{"LAB_CONSUMER_HELPER=" + tc.mode, "GOMAXPROCS=1"})
			cmd.WaitDelay = 2 * time.Second
			if tc.mode == "ignore" {
				cmd.WaitDelay = 100 * time.Millisecond
			}
			var announced consumerReady
			cmd.Stdout = &announced
			observe := func(probe context.Context) (bool, error) {
				if probe != ctx {
					t.Fatal("observer lost its deadline")
				}
				if !announced.Load() || tc.scenario == "timeout" {
					return false, nil
				}
				switch tc.scenario {
				case "error":
					return false, probeErr
				case "panic":
					panic(probeErr)
				}
				return true, nil
			}
			var err error
			var caught any
			func() {
				defer func() { caught = recover() }()
				err = runCommand(t.Context(), cmd, func() error { return waitUntil(ctx, stop, cmd, observe) })
			}()
			if cmd.ProcessState == nil {
				t.Fatalf("missing child wait: %v", err)
			}
			if tc.scenario == "panic" {
				if caught != probeErr || !cmd.ProcessState.Success() {
					t.Fatal("observer panic skipped graceful cleanup")
				}
				return
			}
			if caught != nil {
				t.Fatalf("unexpected panic: %v", caught)
			}
			var exit *exec.ExitError
			switch tc.mode {
			case "failed":
				if !errors.As(err, &exit) || exit.ExitCode() != 7 {
					t.Fatalf("lost shutdown failure: %v", err)
				}
			case "ignore":
				if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
					t.Fatalf("missing escalation: %v", err)
				}
			default:
				if !errors.Is(err, tc.want) {
					t.Fatalf("got %v, want %v", err, tc.want)
				}
			}
		})
	}
}
