package main

import (
	"reflect"
	"testing"
)

func TestBaseEnvCopiesArgumentsAndDefaults(t *testing.T) {
	args := []string{"--once"}
	env := baseEnv("timer", "timer", args)
	if env.Name != "timer" || env.Prefix != "timer" {
		t.Fatalf("env identity = %q/%q", env.Name, env.Prefix)
	}
	if !reflect.DeepEqual(env.Args, []string{"--once"}) {
		t.Fatalf("env args = %#v", env.Args)
	}
	if env.Vars == nil || env.Clock == nil {
		t.Fatal("default vars or clock missing")
	}
	args[0] = "--changed"
	if env.Args[0] != "--once" {
		t.Fatal("env args alias caller slice")
	}
}

func TestSupervisorConstants(t *testing.T) {
	if supervisorName != "cron_supervisor" || supervisorPrefix != "cron_supervisor" {
		t.Fatalf("supervisor identity = %q/%q", supervisorName, supervisorPrefix)
	}
}
