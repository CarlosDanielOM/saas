package lab

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func TestFlags(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args, want []string
	}{
		{"timer", nil, []string{"--worker=timer", "--once"}},
		{"timer", []string{"--dry-run"}, []string{"--worker=timer", "--dry-run"}},
		{"timer", []string{"--worker=goals"}, nil},
		{"timer", []string{"--consumer=test"}, nil},
		{"domain-events", []string{"--consumer=one", "--consumer=two"}, nil},
		{"domain-events", []string{"--consumer=one"}, []string{"--worker=domain-events", "--consumer=one", "--once"}},
	} {
		got, err := flags(tc.name, tc.args)
		if !slices.Equal(got, tc.want) || (err != nil) != (tc.want == nil) {
			t.Errorf("%s %q yielded %q, %v", tc.name, tc.args, got, err)
		}
	}
}

// Re-execute only this test binary. No external executables, network or stores.
func TestProcessHelper(t *testing.T) {
	switch os.Getenv("LAB_PROCESS_HELPER") {
	case "output":
		fmt.Print(strings.Repeat("x", outputLimit-1) + "🌙" + strings.Repeat("x", 4*outputLimit))
		fmt.Fprint(os.Stderr, "test error")
		os.Exit(7)
	case "parent", "blocked", "escaped":
		child := exec.Command(os.Args[0], "-test.run=^TestProcessHelper$")
		child.Env = []string{"LAB_PROCESS_HELPER=child", "GOMAXPROCS=1"}
		if os.Getenv("LAB_PROCESS_HELPER") == "escaped" {
			// Ignored signals survive exec. The orphan can only be removed
			// by escalation outside its original parent's process group.
			signal.Ignore(syscall.SIGTERM)
			child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		}
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		fmt.Println(child.Process.Pid)
		if os.Getenv("LAB_PROCESS_HELPER") == "blocked" {
			time.Sleep(10 * time.Second)
		}
		os.Exit(0)
	case "child":
		time.Sleep(10 * time.Second)
	case "graceful":
		term := make(chan os.Signal, 1)
		signal.Notify(term, syscall.SIGTERM)
		select {
		case <-term:
			fmt.Print("received TERM")
			os.Exit(0)
		case <-time.After(5 * time.Second):
			os.Exit(3)
		}
	}
}

func TestBoundedSubprocess(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, stderr, err := execute(ctx, os.Args[0], []string{"-test.run=^TestProcessHelper$"}, []string{"LAB_PROCESS_HELPER=output", "GOMAXPROCS=1"})
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 || stderr != "test error" {
		t.Fatalf("lost exit status or stderr: %v, %q", err, stderr)
	}
	if len(out) > outputLimit+20 || !strings.HasSuffix(out, "[truncated]") || !utf8.ValidString(out) {
		t.Errorf("invalid output capture (%d bytes)", len(out))
	}
}

func TestReapDescendants(t *testing.T) {
	if err := subreaper(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"parent", "blocked", "escaped"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			out, stderr, err := execute(ctx, os.Args[0], []string{"-test.run=^TestProcessHelper$"}, []string{"LAB_PROCESS_HELPER=" + mode, "GOMAXPROCS=1"})
			if mode != "blocked" && err != nil || mode == "blocked" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("wrong status %v, stderr %q", err, stderr)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(out))
			if err != nil || pid <= 0 || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				t.Errorf("grandchild was not started and reaped: %q", out)
			}
		})
	}
}

func TestTimeoutOffersGraceAndPreservesExistingChild(t *testing.T) {
	sibling := exec.Command(os.Args[0], "-test.run=^TestProcessHelper$")
	sibling.Env = []string{"LAB_PROCESS_HELPER=child", "GOMAXPROCS=1"}
	if err := sibling.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := sibling.Process.Kill(); err != nil {
			t.Error("lost unrelated child", err)
		}
		if err := sibling.Wait(); errors.Is(err, syscall.ECHILD) {
			t.Error("reaped unrelated child")
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	out, _, err := execute(ctx, os.Args[0], []string{"-test.run=^TestProcessHelper$"}, []string{"LAB_PROCESS_HELPER=graceful", "GOMAXPROCS=1"})
	if !errors.Is(err, context.DeadlineExceeded) || out != "received TERM" {
		t.Fatalf("timeout skipped graceful termination: %v, %q", err, out)
	}
}

func TestFailureDiagnosticsExcludePayloads(t *testing.T) {
	err := fmt.Errorf("private provider response: %w", context.DeadlineExceeded)
	if got := failure(err); got != "deadline exceeded" {
		t.Error("unsafe timeout diagnostic")
	}
	if strings.Contains(failure(errors.New("https://secret.invalid/private")), "private") {
		t.Error("raw error in diagnostic")
	}
}
