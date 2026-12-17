package functions

import (
	"context"
	"errors"
	"math"
	"reflect"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

type availabilitySetCall struct {
	env        *platform.Env
	kind       string
	channelID  string
	name       string
	enabled    bool
	hasSeconds bool
	seconds    float64
}

type availabilityFakeSetter struct {
	calls []availabilitySetCall
	err   error
}

func (f *availabilityFakeSetter) set(_ context.Context, env *platform.Env, kind, channelID, name string, enabled bool, seconds *float64) error {
	call := availabilitySetCall{
		env:       env,
		kind:      kind,
		channelID: channelID,
		name:      name,
		enabled:   enabled,
	}
	if seconds != nil {
		call.hasSeconds = true
		call.seconds = *seconds
	}
	f.calls = append(f.calls, call)
	return f.err
}

func availabilityTestRegistry(t *testing.T, deps Adapters, setter availabilitySetFunc) *ast.Registry {
	t.Helper()
	registry := ast.NewRegistry()
	if err := availabilityRegister(registry, deps, setter); err != nil {
		t.Fatalf("availabilityRegister: %v", err)
	}
	return registry
}

func availabilityTestCall(env *platform.Env, channelID string) *ast.Call {
	ctx := ast.NewContext()
	ctx.Platform = "twitch"
	ctx.BroadcasterID = channelID
	ctx.UserLevel = 7
	ctx.EnforceFunctionPermissions = true
	return &ast.Call{Env: env, Context: ctx}
}

func availabilityInvoke(t *testing.T, registry *ast.Registry, name string, call *ast.Call, args []ast.Value) string {
	t.Helper()
	handler, _, ok := registry.Lookup(name)
	if !ok {
		t.Fatalf("missing availability function %q", name)
	}
	value, err := handler(context.Background(), call, args)
	if err != nil {
		t.Fatalf("%s handler error: %v", name, err)
	}
	return ValueString(value)
}

func TestAvailabilityRegistrationMetadata(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerAvailabilityFunctions(registry, Adapters{}); err != nil {
		t.Fatalf("registerAvailabilityFunctions: %v", err)
	}
	wantNames := []string{"enable.command", "disable.command", "enable.redemption", "disable.redemption"}
	if got := registry.Names(); !reflect.DeepEqual(got, wantNames) {
		t.Fatalf("registered names = %v, want %v", got, wantNames)
	}
	targets := []struct {
		name       string
		target     string
		enabled    bool
		example    string
		enableWord string
		spanish    string
	}{
		{"enable.command", "command", true, "discord", "Enables", "activar"},
		{"disable.command", "command", false, "discord", "Disables", "desactivar"},
		{"enable.redemption", "redemption", true, "\"Hydrate\"", "Enables", "activar"},
		{"disable.redemption", "redemption", false, "\"Hydrate\"", "Disables", "desactivar"},
	}
	for _, tc := range targets {
		meta, ok := registry.GetMetadata(tc.name)
		if !ok {
			t.Fatalf("missing metadata for %s", tc.name)
		}
		wantDescription := tc.enableWord + " a " + tc.target +
			" in this channel. Quote names containing spaces. Optional 1-604800 seconds restores the previous state after the duration, including after restarts. Repeating the same timed change extends it; omitting duration cancels any pending restoration."
		if meta.Description != wantDescription {
			t.Fatalf("%s description = %q, want %q", tc.name, meta.Description, wantDescription)
		}
		if meta.Syntax != tc.name+" \"name\" [seconds]" || meta.Category != "availability" {
			t.Fatalf("%s syntax/category = %q/%q", tc.name, meta.Syntax, meta.Category)
		}
		wantExamples := []string{tc.name + " " + tc.example, tc.name + " " + tc.example + " 300"}
		if !reflect.DeepEqual(meta.Examples, wantExamples) {
			t.Fatalf("%s examples = %#v, want %#v", tc.name, meta.Examples, wantExamples)
		}
		if meta.MinUserLevel != 7 || meta.Destructive != !tc.enabled {
			t.Fatalf("%s permission/destructive = %d/%v", tc.name, meta.MinUserLevel, meta.Destructive)
		}
		enableLabel := "disable"
		if tc.enabled {
			enableLabel = "enable"
		}
		wantKeywords := []string{enableLabel, tc.target, "temporary", "availability", tc.spanish}
		if !reflect.DeepEqual(meta.Keywords, wantKeywords) {
			t.Fatalf("%s keywords = %#v, want %#v", tc.name, meta.Keywords, wantKeywords)
		}
		if meta.PlanTier != "" || len(meta.Aliases) != 0 || len(meta.Surfaces) != 0 {
			t.Fatalf("%s unexpected plan/aliases/surfaces: %q/%#v/%#v", tc.name, meta.PlanTier, meta.Aliases, meta.Surfaces)
		}
	}
}

func TestAvailabilityHandlerUsage(t *testing.T) {
	setter := &availabilityFakeSetter{}
	registry := availabilityTestRegistry(t, Adapters{}, setter.set)
	usage := `Usage: $(disable.command "name" [seconds]) — quote names containing spaces`
	cases := [][]ast.Value{
		nil,
		{"foo", "bar", "baz"},
		{""},
		{nil},
		{" \t\n"},
		{"\uFEFF  "},
		{"\u00A0"},
	}
	for _, args := range cases {
		call := availabilityTestCall(&platform.Env{}, "canal-ñ😀")
		if got := availabilityInvoke(t, registry, "disable.command", call, args); got != usage {
			t.Fatalf("args %#v result = %q, want usage %q", args, got, usage)
		}
	}
	if len(setter.calls) != 0 {
		t.Fatalf("usage invoked setter: %#v", setter.calls)
	}
	redemptionUsage := `Usage: $(enable.redemption "name" [seconds]) — quote names containing spaces`
	if got := availabilityInvoke(t, registry, "enable.redemption", availabilityTestCall(&platform.Env{}, "canal"), nil); got != redemptionUsage {
		t.Fatalf("redemption usage = %q, want %q", got, redemptionUsage)
	}
}

func TestAvailabilityHandlerTrimsAndPreservesUTF8(t *testing.T) {
	setter := &availabilityFakeSetter{}
	callEnv := &platform.Env{Vars: platform.MapVars{"INTERNAL_API_URL": "http://call.test"}}
	depsEnv := &platform.Env{Vars: platform.MapVars{"INTERNAL_API_URL": "http://deps.test"}}
	registry := availabilityTestRegistry(t, Adapters{Env: depsEnv}, setter.set)

	call := availabilityTestCall(callEnv, "canal-ñ😀")
	if got := availabilityInvoke(t, registry, "enable.command", call, []ast.Value{"  !discord  "}); got != "" {
		t.Fatalf("enable.command result = %q", got)
	}
	if got := availabilityInvoke(t, registry, "disable.redemption", call, []ast.Value{"\uFEFF ñandú 😀 \t"}); got != "" {
		t.Fatalf("disable.redemption result = %q", got)
	}
	if len(setter.calls) != 2 {
		t.Fatalf("setter calls = %d, want 2", len(setter.calls))
	}
	first := setter.calls[0]
	if first.env != callEnv || first.kind != "command" || first.channelID != "canal-ñ😀" || first.name != "!discord" || !first.enabled || first.hasSeconds {
		t.Fatalf("first setter call = %+v", first)
	}
	second := setter.calls[1]
	if second.env != callEnv || second.kind != "redemption" || second.channelID != "canal-ñ😀" || second.name != "ñandú 😀" || second.enabled || second.hasSeconds {
		t.Fatalf("second setter call = %+v", second)
	}

	fallbackCall := &ast.Call{Context: ast.NewContext()}
	fallbackCall.Context.BroadcasterID = "canal-fallback"
	if got := availabilityInvoke(t, registry, "disable.command", fallbackCall, []ast.Value{"discord"}); got != "" {
		t.Fatalf("fallback env result = %q", got)
	}
	if len(setter.calls) != 3 || setter.calls[2].env != depsEnv {
		t.Fatalf("fallback env call = %#v", setter.calls)
	}
}

func TestAvailabilitySecondsConversion(t *testing.T) {
	setter := &availabilityFakeSetter{}
	registry := availabilityTestRegistry(t, Adapters{}, setter.set)
	cases := []struct {
		name       string
		input      ast.Value
		want       float64
		wantNaN    bool
		wantPosInf bool
		wantNegInf bool
	}{
		{"string integer", "300", 300, false, false, false},
		{"int", 60, 60, false, false, false},
		{"float", 1.5, 1.5, false, false, false},
		{"numeric string fraction", "1.5", 1.5, false, false, false},
		{"hex string", "0x10", 16, false, false, false},
		{"bool true", true, 1, false, false, false},
		{"bool false", false, 0, false, false, false},
		{"nil", nil, 0, false, false, false},
		{"blank", " ", 0, false, false, false},
		{"invalid", "nope", 0, true, false, false},
		{"infinity", "Infinity", 0, false, true, false},
		{"negative infinity", "-Infinity", 0, false, false, true},
		{"array one", []string{"5"}, 5, false, false, false},
		{"array empty", []string{}, 0, false, false, false},
		{"array many", []string{"a", "b"}, 0, true, false, false},
		{"max", "604800", 604800, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setter.calls = nil
			call := availabilityTestCall(&platform.Env{}, "canal-ñ😀")
			if got := availabilityInvoke(t, registry, "enable.command", call, []ast.Value{"discord", tc.input}); got != "" {
				t.Fatalf("result = %q", got)
			}
			if len(setter.calls) != 1 || !setter.calls[0].hasSeconds {
				t.Fatalf("seconds were not passed: %#v", setter.calls)
			}
			got := setter.calls[0].seconds
			switch {
			case tc.wantNaN:
				if !math.IsNaN(got) {
					t.Fatalf("seconds = %v, want NaN", got)
				}
			case tc.wantPosInf:
				if !math.IsInf(got, 1) {
					t.Fatalf("seconds = %v, want +Inf", got)
				}
			case tc.wantNegInf:
				if !math.IsInf(got, -1) {
					t.Fatalf("seconds = %v, want -Inf", got)
				}
			default:
				if got != tc.want {
					t.Fatalf("seconds = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestAvailabilitySetterErrorFormatting(t *testing.T) {
	setterErr := errors.New("State saved; synchronization will retry automatically: proveedor caído ñ😀")
	setter := &availabilityFakeSetter{err: setterErr}
	registry := availabilityTestRegistry(t, Adapters{}, setter.set)
	call := availabilityTestCall(&platform.Env{}, "canal-ñ😀")
	got := availabilityInvoke(t, registry, "disable.redemption", call, []ast.Value{"Hydrate ñ😀", "60"})
	want := "disable.redemption: State saved; synchronization will retry automatically: proveedor caído ñ😀"
	if got != want {
		t.Fatalf("error result = %q, want %q", got, want)
	}
	if len(setter.calls) != 1 || setter.calls[0].name != "Hydrate ñ😀" || !setter.calls[0].hasSeconds || setter.calls[0].seconds != 60 || setter.calls[0].enabled {
		t.Fatalf("setter call = %#v", setter.calls)
	}
}

func TestAvailabilityRealServiceValidationAndProviderErrors(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerAvailabilityFunctions(registry, Adapters{}); err != nil {
		t.Fatalf("registerAvailabilityFunctions: %v", err)
	}
	for _, seconds := range []ast.Value{"0", "604801", "1.5", "-1", "nope", "Infinity", nil} {
		call := availabilityTestCall(&platform.Env{}, "canal-ñ😀")
		got := availabilityInvoke(t, registry, "enable.command", call, []ast.Value{"discord", seconds})
		want := "enable.command: Duration must be a whole number of seconds from 1 to 604800"
		if got != want {
			t.Fatalf("seconds %#v result = %q, want %q", seconds, got, want)
		}
	}
	missingChannel := availabilityTestCall(&platform.Env{}, "")
	got := availabilityInvoke(t, registry, "enable.command", missingChannel, []ast.Value{"discord"})
	if got != "enable.command: A channel and target name are required" {
		t.Fatalf("missing channel result = %q", got)
	}
	providerCall := availabilityTestCall(&platform.Env{}, "canal-ñ😀")
	got = availabilityInvoke(t, registry, "disable.redemption", providerCall, []ast.Value{"Hydrate ñ😀", "60"})
	if got != "disable.redemption: availability database unavailable" {
		t.Fatalf("provider error result = %q", got)
	}
	nilEnvCall := availabilityTestCall(nil, "canal-ñ😀")
	got = availabilityInvoke(t, registry, "enable.command", nilEnvCall, []ast.Value{"discord"})
	if got != "enable.command: availability database unavailable" {
		t.Fatalf("nil env provider error result = %q", got)
	}
}

func TestAvailabilityEvaluatorPermissionGate(t *testing.T) {
	setter := &availabilityFakeSetter{}
	registry := availabilityTestRegistry(t, Adapters{}, setter.set)
	env := &platform.Env{}
	names := []string{"enable.command", "disable.command", "enable.redemption", "disable.redemption"}
	for _, name := range names {
		parsed := ast.Parse("$(" + name + " discord)")
		if parsed.Error != "" {
			t.Fatalf("Parse(%s) error: %q", name, parsed.Error)
		}
		deniedContext := ast.NewContext()
		deniedContext.BroadcasterID = "canal-ñ😀"
		deniedContext.UserLevel = 1
		deniedContext.EnforceFunctionPermissions = true
		value, err := ast.EvaluateNode(context.Background(), parsed.Ast, &ast.Call{Env: env, Context: deniedContext}, registry)
		if err != nil {
			t.Fatalf("EvaluateNode denied %s error: %v", name, err)
		}
		want := ast.BuildPermissionDeniedMessage(name, 7, 1)
		if ValueString(value) != want {
			t.Fatalf("%s permission gate = %q, want %q", name, ValueString(value), want)
		}
	}
	if len(setter.calls) != 0 {
		t.Fatalf("permission gate invoked setter: %#v", setter.calls)
	}
	authoredContext := ast.NewContext()
	authoredContext.BroadcasterID = "canal-ñ😀"
	authoredContext.UserLevel = 1
	authoredContext.EnforceFunctionPermissions = false
	parsed := ast.Parse("$(disable.command discord)")
	if parsed.Error != "" {
		t.Fatalf("Parse authored error: %q", parsed.Error)
	}
	value, err := ast.EvaluateNode(context.Background(), parsed.Ast, &ast.Call{Env: env, Context: authoredContext}, registry)
	if err != nil {
		t.Fatalf("EvaluateNode authored error: %v", err)
	}
	if ValueString(value) != "" {
		t.Fatalf("authored value = %q", ValueString(value))
	}
	if len(setter.calls) != 1 || setter.calls[0].kind != "command" || setter.calls[0].channelID != "canal-ñ😀" || setter.calls[0].name != "discord" || setter.calls[0].enabled {
		t.Fatalf("authored setter calls = %#v", setter.calls)
	}
}
