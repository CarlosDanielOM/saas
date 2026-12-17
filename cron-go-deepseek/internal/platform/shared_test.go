package platform

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"
)

func TestSharedVarOrAndEnvOr(t *testing.T) {
	vars := MapVars{"SET": "value", "EMPTY": ""}
	if got := VarOr(vars, "SET", "fallback"); got != "value" {
		t.Fatalf("VarOr set = %q", got)
	}
	if got := VarOr(vars, "EMPTY", "fallback"); got != "fallback" {
		t.Fatalf("VarOr empty = %q", got)
	}
	if got := VarOr(vars, "MISSING", "fallback"); got != "fallback" {
		t.Fatalf("VarOr missing = %q", got)
	}
	if got := VarOr(nil, "SET", "fallback"); got != "fallback" {
		t.Fatalf("VarOr nil = %q", got)
	}
	if got := EnvOr(&Env{Vars: vars}, "SET", "fallback"); got != "value" {
		t.Fatalf("EnvOr set = %q", got)
	}
	if got := EnvOr(nil, "SET", "fallback"); got != "fallback" {
		t.Fatalf("EnvOr nil = %q", got)
	}
}

func TestSharedJSTruthyAndNumbers(t *testing.T) {
	truthy := []any{"0", 1, uint64(1), float32(0.5), struct{}{}}
	for _, value := range truthy {
		if !JSTruthy(value) {
			t.Fatalf("JSTruthy(%#v) = false", value)
		}
	}
	falsy := []any{nil, "", false, 0, int64(0), uint(0), float64(0), math.NaN(), float32(0)}
	for _, value := range falsy {
		if JSTruthy(value) {
			t.Fatalf("JSTruthy(%#v) = true", value)
		}
	}

	if number, ok := NumberValue(json.Number("1.5")); !ok || number != 1.5 {
		t.Fatalf("NumberValue(json.Number) = %v, %v", number, ok)
	}
	if _, ok := NumberValue("1.5"); ok {
		t.Fatal("NumberValue(string) must fail")
	}
	if _, ok := NumberValue(json.Number("bad")); ok {
		t.Fatal("NumberValue(invalid json.Number) must fail")
	}
	if number, ok := FiniteNumber(float64(2)); !ok || number != 2 {
		t.Fatalf("FiniteNumber = %v, %v", number, ok)
	}
	if _, ok := FiniteNumber(math.NaN()); ok {
		t.Fatal("FiniteNumber(NaN) must fail")
	}
	if _, ok := FiniteNumber(math.Inf(1)); ok {
		t.Fatal("FiniteNumber(Inf) must fail")
	}
	if number, ok := NumberValue(math.Inf(1)); !ok || !math.IsInf(number, 1) {
		t.Fatalf("NumberValue(Inf) = %v, %v", number, ok)
	}
}

func TestSharedRoundFloorAndPointers(t *testing.T) {
	cases := []struct{ in, want float64 }{
		{0.5, 1}, {-0.5, 0}, {1.5, 2}, {-1.5, -1}, {2.4, 2},
	}
	for _, tc := range cases {
		if got := RoundJS(tc.in); got != tc.want {
			t.Fatalf("RoundJS(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
	if got := RoundJS(math.NaN()); !math.IsNaN(got) {
		t.Fatalf("RoundJS(NaN) = %v", got)
	}
	if got := FloorDiv(-1500, 1000); got != -2 {
		t.Fatalf("FloorDiv(-1500, 1000) = %d", got)
	}
	if got := FloorDiv(1500, 1000); got != 1 {
		t.Fatalf("FloorDiv(1500, 1000) = %d", got)
	}
	if got := FloorDiv(5, -2); got != -3 {
		t.Fatalf("FloorDiv(5, -2) = %d", got)
	}
	if got := FirstNonNil(nil, "x", "y"); got != "x" {
		t.Fatalf("FirstNonNil = %v", got)
	}
	if got := FirstNonNil(nil, nil); got != nil {
		t.Fatalf("FirstNonNil all nil = %v", got)
	}

	original := "text"
	pointer := Pointer(original)
	original = "changed"
	if *pointer != "text" {
		t.Fatalf("Pointer copied value = %q", *pointer)
	}
	copied := CopyPointer(pointer)
	*pointer = "mutated"
	if *copied != "text" {
		t.Fatalf("CopyPointer not independent = %q", *copied)
	}
	var nilPointer *string
	if CopyPointer(nilPointer) != nil {
		t.Fatal("CopyPointer(nil) must be nil")
	}
}

func TestSharedEscapeHTMLPreservesUTF8(t *testing.T) {
	if got := EscapeHTML(`<a href="x">&'ñ😀`); got != `&lt;a href=&quot;x&quot;&gt;&amp;&#x27;ñ😀` {
		t.Fatalf("EscapeHTML = %q", got)
	}
	if got := EscapeHTML("plain ñ😀"); got != "plain ñ😀" {
		t.Fatalf("EscapeHTML plain = %q", got)
	}
}

func TestSharedPrettyJSONMatchesStringifyShape(t *testing.T) {
	value := struct {
		HTML   string `json:"html"`
		Text   string `json:"text"`
		Nested struct {
			Flag bool `json:"flag"`
		} `json:"nested"`
	}{HTML: "<x>&", Text: "ñ😀\u2028", Nested: struct {
		Flag bool `json:"flag"`
	}{Flag: true}}
	want := "{\n  \"html\": \"<x>&\",\n  \"text\": \"ñ😀\u2028\",\n  \"nested\": {\n    \"flag\": true\n  }\n}"
	if got := PrettyJSON(value); got != want {
		t.Fatalf("PrettyJSON =\n%s\nwant:\n%s", got, want)
	}
	if got := PrettyJSON(map[string]any{"bad": func() {}}); got != "{}" {
		t.Fatalf("PrettyJSON invalid = %q", got)
	}
}

func TestSharedDurationAndScheduling(t *testing.T) {
	if got := MillisecondsDuration(12.5); got != 12500*time.Microsecond {
		t.Fatalf("MillisecondsDuration = %s", got)
	}
	if got := MillisecondsDuration(-1); got != 0 {
		t.Fatalf("MillisecondsDuration negative = %s", got)
	}
	if got := MillisecondsDuration(math.MaxFloat64); got != time.Duration(math.MaxInt64) {
		t.Fatalf("MillisecondsDuration overflow = %s", got)
	}
	if got := SecondsDuration(1.5); got != 1500*time.Millisecond {
		t.Fatalf("SecondsDuration = %s", got)
	}
	if got := SecondsDuration(-1); got != 0 {
		t.Fatalf("SecondsDuration negative = %s", got)
	}
	if got := SecondsDuration(math.MaxFloat64); got != time.Duration(math.MaxInt64) {
		t.Fatalf("SecondsDuration overflow = %s", got)
	}

	afternoon := time.Date(2026, 12, 17, 12, 34, 56, 789000000, time.UTC)
	if got := NextUTCMidnight(afternoon); !got.Equal(time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("NextUTCMidnight = %s", got)
	}
	midnight := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	if got := UntilNextUTCMidnight(midnight); got != 24*time.Hour {
		t.Fatalf("UntilNextUTCMidnight midnight = %s", got)
	}
	if got := UntilNextUTCMidnight(time.Date(2026, 12, 17, 23, 59, 59, 999000000, time.UTC)); got != time.Millisecond {
		t.Fatalf("UntilNextUTCMidnight before midnight = %s", got)
	}

	at := time.UnixMilli(123).UTC()
	if got := PlanCacheVersion(at, "evt"); got != "0000000000123:evt" {
		t.Fatalf("PlanCacheVersion = %q", got)
	}
	if PlanCacheVersion(time.Time{}, "evt") != "" || PlanCacheVersion(at, "") != "" {
		t.Fatal("PlanCacheVersion must be empty for zero time or key")
	}
}

func TestSharedContextHelpers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), struct{}{}, "kept"))
	cancel()
	cleanup, cleanupCancel := CleanupContext(ctx, 5*time.Second)
	defer cleanupCancel()
	if cleanup.Err() != nil {
		t.Fatalf("CleanupContext inherited cancellation: %v", cleanup.Err())
	}
	if cleanup.Value(struct{}{}) != "kept" {
		t.Fatalf("CleanupContext lost value: %v", cleanup.Value(struct{}{}))
	}
	deadline, ok := cleanup.Deadline()
	if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 5*time.Second {
		t.Fatalf("CleanupContext deadline = %v, %v", deadline, ok)
	}

	runCtx, cancelRun := context.WithCancel(context.Background())
	cancelRun()
	merged, mergedCancel := MergedPassContext(context.Background(), runCtx)
	defer mergedCancel()
	if merged.Err() == nil {
		t.Fatal("MergedPassContext must follow an already-cancelled run context")
	}

	parent, cancelParent := context.WithCancel(context.Background())
	mergedParent, mergedParentCancel := MergedPassContext(parent, context.Background())
	defer mergedParentCancel()
	cancelParent()
	if mergedParent.Err() == nil {
		t.Fatal("MergedPassContext must follow parent cancellation")
	}
}
