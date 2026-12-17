package supervisor

import (
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"dimacron/internal/registry"
)

func parseEnvMap(t *testing.T, env []string) map[string]string {
	t.Helper()
	out := make(map[string]string, len(env))
	for _, entry := range env {
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			t.Fatalf("invalid env entry %q", entry)
		}
		key := entry[:idx]
		if _, exists := out[key]; exists {
			t.Fatalf("duplicate env key %q", key)
		}
		out[key] = entry[idx+1:]
	}
	return out
}

func TestResolveWorkerLaunchArgsAndEnvRestrictions(t *testing.T) {
	parent := []string{
		"PATH=/usr/bin",
		"LABEL=ñandú😀",
		"GROWTH_BUSINESS_KEY=business",
		"GROWTH_HMAC_KEY=hmac",
		"GROWTH_INGEST_KEY=ingest",
		"GROWTH_URL=http://growth",
		"CRON_SUPERVISOR=false",
		"CRON_WORKER_NAME=previous",
		"DUP=first",
		"DUP=second",
	}
	cases := []struct {
		name  string
		count int
		want  map[string]bool
	}{
		{
			name:  "growth-commercial",
			count: 8,
			want: map[string]bool{
				"GROWTH_BUSINESS_KEY": true,
				"GROWTH_HMAC_KEY":     true,
				"GROWTH_INGEST_KEY":   false,
				"GROWTH_URL":          true,
			},
		},
		{
			name:  "growth-delivery",
			count: 7,
			want: map[string]bool{
				"GROWTH_BUSINESS_KEY": false,
				"GROWTH_HMAC_KEY":     false,
				"GROWTH_INGEST_KEY":   true,
				"GROWTH_URL":          true,
			},
		},
		{
			name:  "timer",
			count: 6,
			want: map[string]bool{
				"GROWTH_BUSINESS_KEY": false,
				"GROWTH_HMAC_KEY":     true,
				"GROWTH_INGEST_KEY":   false,
				"GROWTH_URL":          false,
			},
		},
	}
	for _, tc := range cases {
		cfg := config{dryRun: true, once: true, restartDelay: 5 * time.Second, restartDelayMs: 5000}
		spec := resolveWorkerLaunch(registry.Worker{Name: tc.name}, cfg, "/srv/dimacron", parent)
		if spec.command != "/srv/dimacron" {
			t.Errorf("%s: command = %q", tc.name, spec.command)
		}
		wantArgs := []string{"--worker=" + tc.name, "--dry-run", "--once"}
		if !reflect.DeepEqual(spec.args, wantArgs) {
			t.Errorf("%s: args = %v, want %v", tc.name, spec.args, wantArgs)
		}
		env := parseEnvMap(t, spec.env)
		if len(env) != tc.count {
			t.Errorf("%s: env has %d keys, want %d: %v", tc.name, len(env), tc.count, env)
		}
		if env["PATH"] != "/usr/bin" {
			t.Errorf("%s: PATH = %q", tc.name, env["PATH"])
		}
		if env["LABEL"] != "ñandú😀" {
			t.Errorf("%s: LABEL = %q", tc.name, env["LABEL"])
		}
		if env["DUP"] != "second" {
			t.Errorf("%s: DUP = %q", tc.name, env["DUP"])
		}
		if env["CRON_SUPERVISOR"] != "true" {
			t.Errorf("%s: CRON_SUPERVISOR = %q", tc.name, env["CRON_SUPERVISOR"])
		}
		if env["CRON_WORKER_NAME"] != tc.name {
			t.Errorf("%s: CRON_WORKER_NAME = %q", tc.name, env["CRON_WORKER_NAME"])
		}
		for key, present := range tc.want {
			_, ok := env[key]
			if ok != present {
				t.Errorf("%s: %s present = %v, want %v", tc.name, key, ok, present)
			}
		}
	}

	spec := resolveWorkerLaunch(registry.Worker{Name: "duel"}, config{restartDelay: time.Second}, "dimacron", []string{"A=B"})
	if !reflect.DeepEqual(spec.args, []string{"--worker=duel"}) {
		t.Errorf("no flags args = %v", spec.args)
	}
}

func TestSignalAndErrorCodeHelpers(t *testing.T) {
	if got := signalName(syscall.SIGTERM); got != "SIGTERM" {
		t.Errorf("signalName(SIGTERM) = %q", got)
	}
	if got := signalName(syscall.SIGINT); got != "SIGINT" {
		t.Errorf("signalName(SIGINT) = %q", got)
	}
	if got := signalName(syscall.SIGKILL); got != "SIGKILL" {
		t.Errorf("signalName(SIGKILL) = %q", got)
	}
	if got := workerErrorCode(nil); got != "CRON_WORKER_PROCESS" {
		t.Errorf("workerErrorCode(nil) = %q", got)
	}
	if got := workerErrorCode(errors.New("boom")); got != "CRON_WORKER_PROCESS" {
		t.Errorf("workerErrorCode(plain) = %q", got)
	}
	if got := workerErrorCode(syscall.ENOENT); got != "ENOENT" {
		t.Errorf("workerErrorCode(ENOENT) = %q", got)
	}
	if got := workerErrorCode(&os.PathError{Op: "start", Path: "x", Err: syscall.EACCES}); got != "EACCES" {
		t.Errorf("workerErrorCode(PathError EACCES) = %q", got)
	}
	if got := workerErrorCode(exec.ErrNotFound); got != "ENOENT" {
		t.Errorf("workerErrorCode(exec.ErrNotFound) = %q", got)
	}
}
