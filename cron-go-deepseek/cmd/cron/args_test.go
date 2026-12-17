package main

import (
	"reflect"
	"testing"
)

func TestParseCommandLine(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		worker  string
		rest    []string
		wantErr bool
	}{
		{
			name:   "equals form",
			args:   []string{"--worker=timer"},
			worker: "timer",
			rest:   []string{},
		},
		{
			name:   "space form",
			args:   []string{"--worker", "timer"},
			worker: "timer",
			rest:   []string{},
		},
		{
			name:   "mixed flags preserve order",
			args:   []string{"--once", "--worker=growth-delivery", "--dry-run"},
			worker: "growth-delivery",
			rest:   []string{"--once", "--dry-run"},
		},
		{
			name:   "space form at end preserves leading flags",
			args:   []string{"--dry-run", "--worker", "domain-events", "--consumer=raid-history-v1"},
			worker: "domain-events",
			rest:   []string{"--dry-run", "--consumer=raid-history-v1"},
		},
		{
			name: "worker flag before double dash only",
			args: []string{"--", "--worker=timer"},
			rest: []string{"--", "--worker=timer"},
		},
		{
			name: "unknown flags preserved for worker",
			args: []string{"--custom=value"},
			rest: []string{"--custom=value"},
		},
		{
			name:    "missing separate value",
			args:    []string{"--worker"},
			wantErr: true,
		},
		{
			name:    "next flag is not a worker name",
			args:    []string{"--worker", "--once"},
			wantErr: true,
		},
		{
			name:    "empty equals value",
			args:    []string{"--worker="},
			wantErr: true,
		},
		{
			name:    "duplicate forms",
			args:    []string{"--worker=timer", "--worker", "goals"},
			wantErr: true,
		},
		{
			name:    "duplicate equals forms",
			args:    []string{"--worker=goals", "--worker=goals"},
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseCommandLine(test.args)
			if test.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Worker != test.worker {
				t.Fatalf("worker = %q, want %q", got.Worker, test.worker)
			}
			if !reflect.DeepEqual(got.Args, test.rest) {
				t.Fatalf("args = %#v, want %#v", got.Args, test.rest)
			}
		})
	}
}

func TestParseCommandLineDoesNotAliasInput(t *testing.T) {
	args := []string{"--once", "--dry-run"}
	parsed, err := parseCommandLine(args)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	args[0] = "--changed"
	if parsed.Args[0] != "--once" {
		t.Fatalf("parsed args alias input: %#v", parsed.Args)
	}
}
