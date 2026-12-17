package functions

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

// The trigger fixture must never report AI usage through the shared recorder.
func (p *triggerTestProvider) RecordAIRequested(string, string) {
	p.t.Error("trigger reported an AI request")
}

func (p *triggerTestProvider) RecordAIAnswered(string, string, int64, int64) {
	p.t.Error("trigger reported an AI answer")
}

func TestStringAndNameUTF8(t *testing.T) {
	for _, test := range []struct {
		name string
		args []any
		want string
	}{
		{"upper", []any{"Straße"}, "STRASSE"},
		{"slice", []any{"-", "3", "-", "1", "🎵a星🍵"}, "a星"},
		{"slice", []any{"2", 1, "abc"}, ""},
		{"length", []any{"café", "🎵"}, "6"},
		{"capitalize", []any{"𐐨abc"}, "𐐀abc"},
		{"title", []any{"éÉ!\uFEFFσς"}, "Éé!\uFEFFΣς"},
		{"replace", []any{"🎵", "$1", "🎵🎵"}, "$1$1"},
	} {
		got, err := stringValue(&ast.Call{Name: test.name, Args: test.args})
		if err != nil || got != test.want {
			t.Errorf("%s = %v, %v", test.name, got, err)
		}
	}
	ec := &ast.ExecutionContext{UserLogin: "fallback", EventData: map[string]any{"chatter_user_name": "Éá_🎵Ⅳ９"}}
	c := &ast.Call{Exec: ec, Args: []any{"ignore symbols", "NUMBERS"}}
	if got, _ := userName(c); got != "Éá" {
		t.Fatal(got)
	}
	ec.EventData["chatter_user_name"] = "🎵９"
	if got, _ := userName(c); got != "viewer" {
		t.Fatal(got)
	}
	c.Args = []any{"$(*%"}
	if got, _ := userTarget(c); got != "\\$(\\*\\%" {
		t.Fatal(got)
	}
}

type userFailMongo struct{ calls int }

func (m *userFailMongo) Database(context.Context, string) (*mongo.Database, error) {
	m.calls++
	return nil, errors.New("offline")
}

func TestBlacklistFailureAndSelection(t *testing.T) {
	provider := &userFailMongo{}
	d := Deps{Env: &core.Env{Mongo: provider}}
	ec := &ast.ExecutionContext{Run: &ast.Run{}}
	for range 2 {
		got, err := userRandom(&ast.Call{Ctx: t.Context(), Exec: ec}, d)
		if err != nil || got != "<unable to load randomuser blacklist>" {
			t.Fatal(got, err)
		}
	}
	if provider.calls != 1 {
		t.Fatal(provider.calls)
	}
	users := []userChatter{{"one", "É"}, {"two", "星"}}
	pick := func(n int) int { return 0 }
	if got := userPick(ec, users, map[string]bool{"é": true}, false, pick); got != "星" {
		t.Fatal(got)
	}
	if got := userPick(ec, users, nil, true, pick); got != "É" {
		t.Fatal(got)
	}
	if got := userPick(ec, users, nil, true, pick); got != "<no eligible chatters>" {
		t.Fatal(got)
	}
}

func TestCountSignedAndBits(t *testing.T) {
	ec := &ast.ExecutionContext{Argument: "-3x", Count: 10, ExtraContext: map[string]any{"bits": 50}}
	for _, tc := range []struct {
		name, want string
		args       []any
	}{
		{"count", "7", nil}, {"scount", "8", nil}, {"count", "20", []any{"+1+2x"}}, {"bits", "50", nil},
	} {
		got, err := countValue(&ast.Call{Exec: ec, Name: tc.name, Args: tc.args})
		if err != nil || got != tc.want || !ec.CountModified {
			t.Fatal(got, err)
		}
	}
}

type delayClock struct {
	core.RealClock
	slept time.Duration
}

func (d *delayClock) Sleep(ctx context.Context, duration time.Duration) error {
	d.slept = duration
	return ctx.Err()
}

func TestGroupOrderRandomAndDelay(t *testing.T) {
	clock := &delayClock{}
	d := Deps{Env: &core.Env{Clock: clock}, Rand: func(n int) int { return n - 1 }}
	groups := Groups(d)
	var names []string
	r := ast.NewRegistry()
	for _, group := range groups {
		names = append(names, group.Name)
		switch group.Name {
		case "user", "random", "count", "delay", "string":
			if err := group.Register(r); err != nil {
				t.Fatal(err)
			}
		}
	}
	if strings.Join(names, " ") != "overlay availability roulette user random moderation twitch count channel interaction clip followage eventsub tts pet widget goals trigger delay chat defense pin string" {
		t.Fatal(names)
	}
	if len(r.All()) != 18 {
		t.Fatalf("registered %d handlers", len(r.All()))
	}
	for _, entry := range r.All() {
		if entry.Metadata == nil || entry.Metadata.Syntax == "" || entry.Metadata.RequiredLevel() != 1 {
			t.Fatal(entry.Name)
		}
	}
	ec := ast.NewExecutionContext()
	invoke := func(name, want string, args ...any) {
		t.Helper()
		entry, ok := r.Lookup(name)
		if !ok {
			t.Fatal(name)
		}
		got, err := entry.Handler(&ast.Call{Ctx: t.Context(), Name: name, Args: args, Exec: ec})
		if err != nil || got != want {
			t.Fatal(name, got, err)
		}
	}
	invoke("random", "99", 0)
	invoke("random", "16", "17abc")
	invoke("random", "-5", "-5")
	invoke("delay", "delay: missing argument (seconds)")
	invoke("delay", "delay: must be between 0 and 60 seconds", "60.001")
	invoke("delay", "delay: \"bad\" is not a valid number", "bad")
	invoke("delay", "", "0.0126")
	if clock.slept != 13*time.Millisecond {
		t.Fatal(clock.slept)
	}
	invoke("break", "")
	if ec.LoopExit != ast.LoopBreak {
		t.Fatal(ec.LoopExit)
	}
	invoke("continue", "")
	if ec.LoopExit != ast.LoopContinue {
		t.Fatal(ec.LoopExit)
	}
}
