package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	"dimacron/internal/core"
	"dimacron/internal/supervisor"
)

func TestDispatch(t *testing.T) {
	for _, tc := range []struct {
		input, want string
		childName   string
	}{
		{"", "", ""},
		{"--once --dry-run", "--once --dry-run", ""},
		{"--worker=timer --once", "--worker=timer --once", "timer"},
		{"--dry-run --worker timer", "--dry-run --worker=timer", ""},
		{"--worker domain-events --consumer=raid-history-v1 --once",
			"--worker=domain-events --consumer=raid-history-v1 --once", "domain-events"},
		{"--consumer=polar-gifts-v1 --worker=domain-events --dry-run",
			"--consumer=polar-gifts-v1 --worker=domain-events --dry-run", ""},
	} {
		t.Run(tc.input, func(t *testing.T) {
			vars := core.MapVars{}
			if tc.childName != "" {
				vars["CRON_SUPERVISOR"] = "true"
				vars["CRON_WORKER_NAME"] = tc.childName
			}
			env := &core.Env{Args: strings.Fields(tc.input), Vars: vars}
			calls := 0
			code := run(t.Context(), env, io.Discard, func(ctx context.Context, got *core.Env) error {
				calls++
				if got != env || !slices.Equal(got.Args, strings.Fields(tc.want)) ||
					got.Vars.Get("CRON_WORKER_NAME") != tc.childName {
					t.Fatalf("unexpected dispatch: %v", got.Args)
				}
				return nil
			}, env.Close)
			if code != 0 || calls != 1 {
				t.Fatalf("exit %d, dispatched %d times", code, calls)
			}
		})
	}
}

func TestRejectInvalidCommandsBeforeDispatch(t *testing.T) {
	for _, input := range []string{
		"--worker", "--worker=", "--worker --dry-run", "--worker=x --worker y",
		"--worke=timer", "--dry-run=false", "--once=false", "--consumer=x", "--worker=timer --consumer=x",
		"--worker=domain-events --consumer=", "--worker=domain-events --consumer x",
		"--worker=domain-events --consumer=x --consumer=y", "--secret=sentinel",
		"child --worker=timer", "child --dry-run",
	} {
		t.Run(input, func(t *testing.T) {
			args, child := strings.CutPrefix(input, "child ")
			vars := core.MapVars{}
			if child {
				vars["CRON_SUPERVISOR"] = "true"
				vars["CRON_WORKER_NAME"] = "domain-events"
			}
			env := &core.Env{Args: strings.Fields(args), Vars: vars}
			var stderr bytes.Buffer
			closed := 0
			code := run(t.Context(), env, &stderr, func(context.Context, *core.Env) error {
				t.Fatal("invalid command dispatched")
				return nil
			}, func(context.Context) error { closed++; return nil })
			if code != 2 || closed != 1 || strings.Contains(stderr.String(), "sentinel") {
				t.Fatalf("exit %d, closed %d times, stderr %q", code, closed, stderr.String())
			}
		})
	}
}

func TestColdWorkerDryRun(t *testing.T) {
	var stdout, stderr bytes.Buffer
	env := core.NewEnv([]string{"--worker", "raid-analytics", "--dry-run", "--once"})
	env.Vars, env.Stdout = core.MapVars{}, &stdout
	// An accidental provider access fails this test without making any calls.
	env.HTTP, env.Redis, env.Mongo = nil, nil, nil
	code := run(t.Context(), env, &stderr, supervisor.Run, env.Close)
	const want = "Raid analytics: one channel per pass, bounded follow-count refresh"
	if code != 0 || strings.TrimSpace(stdout.String()) != want || stderr.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

func TestColdConsumerDryRunWithoutIPC(t *testing.T) {
	var stdout, stderr bytes.Buffer
	env := &core.Env{
		Args:   []string{"--worker=domain-events", "--consumer=raid-history-v1", "--dry-run", "--once"},
		Vars:   core.MapVars{"CRON_SUPERVISOR": "true", "CRON_WORKER_NAME": "domain-events"},
		Stdout: &stdout,
	}
	code := run(t.Context(), env, &stderr, supervisor.Run, env.Close)
	var report struct {
		Config struct {
			Consumer string
			RunOnce  bool
		}
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil || code != 0 ||
		report.Config.Consumer != "raid-history-v1" || !report.Config.RunOnce {
		t.Fatalf("exit %d, config %+v, JSON error %v, stderr %q", code, report.Config, err, stderr.String())
	}
}

func TestUnknownWorkerFailsWithoutEcho(t *testing.T) {
	env := &core.Env{Args: []string{"--worker=sentinel", "--dry-run"}, Vars: core.MapVars{}}
	var stderr bytes.Buffer
	if run(t.Context(), env, &stderr, supervisor.Run, env.Close) == 0 || strings.Contains(stderr.String(), "sentinel") {
		t.Fatalf("unknown worker accepted or echoed: %q", stderr.String())
	}
}
