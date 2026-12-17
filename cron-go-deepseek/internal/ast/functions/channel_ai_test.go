package functions

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/ast/state"
	"dimacron/internal/platform"
)

func TestAINodeContainsAIFunction(t *testing.T) {
	cases := []struct {
		source string
		want   bool
	}{
		{source: "$(ai tell me a joke)", want: true},
		{source: "$(ban viewer 600)", want: false},
		{source: "$(upper $(ai hi))", want: true},
		{source: "$(upper hi)", want: false},
		{source: "plain $(user)", want: false},
	}
	for _, tc := range cases {
		parsed := ast.Parse(tc.source)
		if parsed.Error != "" {
			t.Fatalf("parse %q: %s", tc.source, parsed.Error)
		}
		if got := aiNodeContainsAIFunction(parsed.Ast); got != tc.want {
			t.Fatalf("contains ai %q = %v, want %v", tc.source, got, tc.want)
		}
	}
}

func TestAIHandlerRejectsRecursiveToolContext(t *testing.T) {
	ctx := ast.WithAIToolExecution(context.Background())
	call := &ast.Call{Env: &platform.Env{}, Context: twitchTestContext("ch-1")}
	got, err := twitchAIHandler(ctx, call, []ast.Value{"hola"})
	if err != nil || got != "Error: ai is not available from the AI tool" {
		t.Fatalf("recursive ai = %#v err=%v", got, err)
	}
}

func TestSanitizeAIOutputNativeUTF8(t *testing.T) {
	if got := twitchSanitizeAIOutput("$ ñ % * 😀"); got != `\$ ñ \% \* 😀` {
		t.Fatalf("sanitize = %q", got)
	}
}

type aiToolStateTestStore struct {
	cache map[string]string
	saved []string
}

func (s *aiToolStateTestStore) CacheGet(_ context.Context, key string) (string, bool, error) {
	value, ok := s.cache[key]
	return value, ok, nil
}
func (s *aiToolStateTestStore) CacheSet(_ context.Context, key, value string, _ time.Duration) error {
	s.cache[key] = value
	return nil
}
func (s *aiToolStateTestStore) CacheDel(_ context.Context, key string) error {
	delete(s.cache, key)
	return nil
}
func (s *aiToolStateTestStore) CacheExists(_ context.Context, key string) (bool, error) {
	_, ok := s.cache[key]
	return ok, nil
}
func (s *aiToolStateTestStore) LoadVariable(_ context.Context, _ state.VariableKey) (string, bool, error) {
	s.saved = append(s.saved, "load")
	return "persisted", true, nil
}
func (s *aiToolStateTestStore) SaveVariable(_ context.Context, _ state.VariableKey, value string, _ state.Plan) (bool, error) {
	s.saved = append(s.saved, "save:"+value)
	return true, nil
}
func (s *aiToolStateTestStore) DeleteVariable(_ context.Context, _ state.VariableKey, _ state.Plan) (bool, error) {
	s.saved = append(s.saved, "delete")
	return true, nil
}
func (s *aiToolStateTestStore) ResolveViewerID(_ context.Context, login string) (string, bool, error) {
	return "id-" + login, true, nil
}

func TestAIToolStateKeepsDBVariablesInertAndDelegatesCache(t *testing.T) {
	base := &aiToolStateTestStore{cache: map[string]string{"cache:key": "value"}}
	toolState := &aiToolState{base: base}
	if got, ok, err := toolState.CacheGet(context.Background(), "cache:key"); err != nil || !ok || got != "value" {
		t.Fatalf("cache get = %q %v %v", got, ok, err)
	}
	key := state.VariableKey{Platform: "twitch", ChannelID: "ch-1", Name: "counter"}
	if got, found, err := toolState.LoadVariable(context.Background(), key); err != nil || found || got != "" {
		t.Fatalf("load variable = %q %v %v", got, found, err)
	}
	accepted, err := toolState.SaveVariable(context.Background(), key, "1", state.PlanFree)
	if err != nil || accepted {
		t.Fatalf("free save = %v %v", accepted, err)
	}
	accepted, err = toolState.SaveVariable(context.Background(), key, "1", state.PlanPro)
	if err != nil || !accepted {
		t.Fatalf("pro save = %v %v", accepted, err)
	}
	if len(base.saved) != 0 {
		t.Fatalf("base persisted direct variable calls: %#v", base.saved)
	}
	if id, ok, err := toolState.ResolveViewerID(context.Background(), "viewer"); err != nil || !ok || id != "id-viewer" {
		t.Fatalf("viewer = %q %v %v", id, ok, err)
	}
}
