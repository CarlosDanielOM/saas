package ast

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// miniCommands is a small command handler for reference tests: it marks
// the running command visited, renders it like an authored command and
// returns its message and queued references.
type miniCommands struct {
	eng        *Engine
	defs       map[string]string
	disabled   map[string]bool
	restricted map[string]int
	lookups    []string
	requests   []CommandReferenceRequest
	failWith   error
	panicOn    string
}

func (m *miniCommands) ExecuteReference(ctx context.Context, req CommandReferenceRequest) (ReferenceResult, error) {
	m.lookups = append(m.lookups, req.CommandName)
	m.requests = append(m.requests, req)
	if m.failWith != nil {
		return ReferenceResult{}, m.failWith
	}
	if req.CommandName == m.panicOn {
		panic("handler exploded")
	}
	return m.render(ctx, req.ChannelID, req.CommandName, req.Argument, req.EventData, req.Authorization, &req.State)
}

func (m *miniCommands) render(ctx context.Context, channel, name, argument string, event map[string]any, auth ExecutionAuthorization, state *ReferenceState) (ReferenceResult, error) {
	text, ok := m.defs[name]
	if !ok {
		return ReferenceResult{Error: true, Type: "command_not_found", Message: "Not found"}, nil
	}
	if m.disabled[name] {
		return ReferenceResult{Error: true, Type: "command_disabled"}, nil
	}
	if level := m.restricted[name]; level > 0 && auth.Identity.Level < level {
		return ReferenceResult{Error: true, Type: "permission_denied", Message: "denied"}, nil
	}
	st := ReferenceState{VisitedCommands: map[string]bool{}}
	if state != nil {
		st.Depth, st.Budget, st.TimerDepth = state.Depth, state.Budget, state.TimerDepth
		for k, v := range state.VisitedCommands {
			st.VisitedCommands[k] = v
		}
	}
	st.VisitedCommands[channel+":"+name] = true
	res, err := m.eng.RenderSpecial(ctx, text, SpecialContext{
		ChannelID: channel, EventData: event, Argument: argument, LiteralArguments: true,
		ReferenceState: &st, UserLevel: Level(1),
	}, SpecialDeps{})
	if err != nil {
		return ReferenceResult{}, err
	}
	return ReferenceResult{Message: Trim(res.ParsedText), References: res.References}, nil
}

type activityLog struct{ rows []ActivityInput }

func (a *activityLog) RecordActivity(in ActivityInput) { a.rows = append(a.rows, in) }

type refFixture struct {
	t     *testing.T
	cmds  *miniCommands
	chat  *chatLog
	rows  *activityLog
	log   *testLog
	probe *int
}

func newRefFixture(t *testing.T, defs map[string]string) *refFixture {
	reg := testRegistry(t)
	probe := 0
	_ = reg.Register("probe", func(*Call) (Value, error) { probe++; return "", nil }, nil)
	te := newTestEngine(t, Options{Functions: reg})
	return &refFixture{t: t, cmds: &miniCommands{eng: te.Engine, defs: defs}, chat: &chatLog{}, rows: &activityLog{}, log: te.log, probe: &probe}
}

var refEvent = map[string]any{"chatter_user_id": "77", "chatter_user_login": "viewer", "chatter_user_name": "Viewer"}

func (f *refFixture) delivery() *Delivery {
	return &Delivery{Send: f.chat, Execute: f.cmds, Activity: f.rows, Log: f.log}
}

func (f *refFixture) root(name, argument string) ReferenceResult {
	f.cmds.lookups = append(f.cmds.lookups, name)
	res, err := f.cmds.render(context.Background(), "fixture", name, argument, refEvent,
		ExecutionAuthorization{Origin: "chat", Identity: NewIdentity(1, nil, "", "")}, nil)
	if err != nil || res.Error {
		f.t.Fatalf("root %s: %+v %v", name, res, err)
	}
	return res
}

func (f *refFixture) run(name, argument string, chatEnabled bool) SendResult {
	res := f.root(name, argument)
	out, err := f.delivery().Deliver(context.Background(), "fixture", &DeliveryMessage{ParsedText: res.Message, References: res.References}, chatEnabled)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *refFixture) sent() []string {
	out := []string{}
	for _, line := range f.chat.texts {
		out = append(out, strings.TrimPrefix(line, "fixture: "))
	}
	return out
}

func TestReferencesSendOuterMessageFirst(t *testing.T) {
	f := newRefFixture(t, map[string]string{"socials": "Join us on: #(discord)", "discord": "Discord: https://discord.example/invite"})
	res := f.root("socials", "")
	if res.Message != "Join us on:" || !reflect.DeepEqual(f.cmds.lookups, []string{"socials"}) {
		t.Fatalf("outer = %q lookups %v", res.Message, f.cmds.lookups)
	}
	out, err := f.delivery().Deliver(context.Background(), "fixture", &DeliveryMessage{ParsedText: res.Message, References: res.References}, true)
	if err != nil || out.Sent != 2 {
		t.Fatalf("deliver = %+v %v", out, err)
	}
	if !reflect.DeepEqual(f.sent(), []string{"Join us on:", "Discord: https://discord.example/invite"}) {
		t.Errorf("sent = %v", f.sent())
	}
	req := f.cmds.requests[0]
	if req.EventData["chatter_user_id"] != "77" || req.Authorization.Origin != "authored" || req.State.Depth != 1 {
		t.Errorf("request = %+v", req)
	}
	if len(f.rows.rows) != 1 || f.rows.rows[0].Name != "!discord" || f.rows.rows[0].Outcome != "ok" {
		t.Errorf("activity = %+v", f.rows.rows)
	}
}

func TestReferenceGraphs(t *testing.T) {
	chain := map[string]string{}
	for n := 0; n < 8; n++ {
		chain[fmt.Sprintf("c%d", n)] = fmt.Sprintf("C%d #(c%d)", n, n+1)
	}
	cases := []struct {
		name    string
		defs    map[string]string
		root    string
		sent    []string
		lookups int
	}{
		{"reference only", map[string]string{"socials": "#(discord)", "discord": "Discord"}, "socials", []string{"Discord"}, 2},
		{"direct recursion", map[string]string{"loop": "Once #(loop)"}, "loop", []string{"Once"}, 1},
		{"indirect recursion", map[string]string{"a": "A #(b)", "b": "B #(a)"}, "a", []string{"A", "B"}, 2},
		{"siblings", map[string]string{"root": "Root #(a) #(a)", "a": "A #(b)", "b": "B"}, "root", []string{"Root", "A", "B", "A", "B"}, 5},
		{"depth five", chain, "c0", []string{"C0", "C1", "C2", "C3", "C4", "C5"}, 6},
		{"missing", map[string]string{"root": "Root #(missing) #(disabled)", "disabled": "Do not send"}, "root", []string{"Root"}, 3},
		{"multibyte names", map[string]string{"raíz": "Hola #(ÑANDÚ)", "ñandú": "🐦 ñandú"}, "raíz", []string{"Hola", "🐦 ñandú"}, 2},
	}
	for _, c := range cases {
		f := newRefFixture(t, c.defs)
		f.cmds.disabled = map[string]bool{"disabled": true}
		f.run(c.root, "", true)
		if !reflect.DeepEqual(f.sent(), c.sent) || len(f.cmds.lookups) != c.lookups {
			t.Errorf("%s: sent %v lookups %v", c.name, f.sent(), f.cmds.lookups)
		}
	}
}

func TestSharedReferenceBudget(t *testing.T) {
	f := newRefFixture(t, map[string]string{"root": strings.Repeat("#(a) ", 40), "a": "A #(b) #(b)", "b": "B"})
	f.run("root", "", true)
	if len(f.cmds.lookups) != 1+DefaultReferenceBudget {
		t.Errorf("lookups = %d", len(f.cmds.lookups))
	}
}

func TestReferenceArgumentsStayLiteral(t *testing.T) {
	f := newRefFixture(t, map[string]string{"root": "#(echo &t)", "echo": "You said: &t"})
	f.run("root", "$(probe) ¿qué?", true)
	if !reflect.DeepEqual(f.sent(), []string{"You said: $(probe) ¿qué?"}) || *f.probe != 0 {
		t.Errorf("sent %v probe %d", f.sent(), *f.probe)
	}

	g := newRefFixture(t, map[string]string{"root": "%(v outer) #(echo hello) #(echo goodbye) %(v)", "echo": "%(v inner)&p1 %(v)"})
	g.run("root", "", true)
	if !reflect.DeepEqual(g.sent(), []string{"outer", "hello inner", "goodbye inner"}) {
		t.Errorf("scopes sent %v", g.sent())
	}
}

func TestLLMReferencesKeepCallerIdentity(t *testing.T) {
	f := newRefFixture(t, map[string]string{"restricted": "Do not send"})
	f.cmds.restricted = map[string]int{"restricted": LevelModerator}
	te := newTestEngine(t, Options{})
	ec := NewExecutionContext()
	ec.BroadcasterID = "fixture"
	ec.Authorization = &Authorization{Origin: "llm", Identity: &AuthorizationIdentity{Level: 1, Tags: []string{}}}
	res, err := te.Evaluate(context.Background(), te.Parse(`#(restricted)`).AST, ec)
	if err != nil {
		t.Fatal(err)
	}
	refs := res.Context.Run.TakeReferences()
	if len(refs) != 1 || refs[0].Authorization.Origin != "llm" || refs[0].Authorization.Identity.Level != 1 || refs[0].Effect != nil {
		t.Fatalf("refs = %+v", refs)
	}
	if _, err := f.delivery().Deliver(context.Background(), "fixture", &DeliveryMessage{References: refs}, true); err != nil {
		t.Fatal(err)
	}
	if len(f.sent()) != 0 || len(f.rows.rows) != 1 || f.rows.rows[0].Outcome != "blocked" {
		t.Errorf("sent %v rows %+v", f.sent(), f.rows.rows)
	}
}

func TestDeliveryFailures(t *testing.T) {
	f := newRefFixture(t, map[string]string{"root": "Root #(a)", "a": "A"})
	f.chat.fail = "Root"
	out := f.run("root", "", true)
	if !out.Error || !reflect.DeepEqual(f.cmds.lookups, []string{"root"}) {
		t.Errorf("failed outer = %+v lookups %v", out, f.cmds.lookups)
	}

	g := newRefFixture(t, map[string]string{"root": "Root #(a) #(b)", "a": "A", "b": "B"})
	g.chat.fail = "A"
	out = g.run("root", "", true)
	if !out.Error || !reflect.DeepEqual(g.sent(), []string{"Root"}) || !reflect.DeepEqual(g.cmds.lookups, []string{"root", "a"}) {
		t.Errorf("failed nested = %+v sent %v lookups %v", out, g.sent(), g.cmds.lookups)
	}

	h := newRefFixture(t, map[string]string{"root": "Root #(a)", "a": "A $(probe)"})
	h.run("root", "", false)
	if len(h.sent()) != 0 || *h.probe != 1 {
		t.Errorf("suppressed chat sent %v probe %d", h.sent(), *h.probe)
	}

	for _, mode := range []string{"error", "panic"} {
		k := newRefFixture(t, map[string]string{"root": "Root #(a) #(b)", "a": "A", "b": "B"})
		if mode == "error" {
			k.cmds.failWith = errors.New("mongo down")
		} else {
			k.cmds.panicOn = "a"
		}
		out := k.run("root", "", true)
		if out.Error || !k.log.has("AST command reference failed") {
			t.Errorf("%s: out %+v", mode, out)
		}
		if len(k.rows.rows) == 0 || k.rows.rows[0].Outcome != "failed" || k.rows.rows[0].Data["error"] == "" {
			t.Errorf("%s: rows %+v", mode, k.rows.rows)
		}
		if mode == "panic" && !reflect.DeepEqual(k.sent(), []string{"Root", "B"}) {
			t.Errorf("panic must not stop siblings: %v", k.sent())
		}
	}
}

func TestActivityRows(t *testing.T) {
	event := map[string]any{"message_id": "m1", "chatter_user_id": "5", "chatter_user_login": "ana", "message": map[string]any{"text": "!hola ñ"}}
	row := CommandActivity(CommandAttempt{CommandResult: CommandResult{Outcome: "ok"}, Name: "!Hola", Trigger: TriggerReference, Event: event})
	if row.DedupeKey != "m1:"+TriggerReference+":!hola" || row.Text != "!hola ñ" || row.Actor.Login != "ana" || row.Data["trigger"] != TriggerReference {
		t.Errorf("row = %+v", row)
	}
	if _, ok := CommandResultOutcome("command_not_found", true); ok {
		t.Error("missing commands are not recorded")
	}
	if r, _ := CommandResultOutcome("command_cooldown", true); r != (CommandResult{Outcome: "skipped", Reason: "cooldown"}) {
		t.Errorf("cooldown = %+v", r)
	}
	RecordCommandActivity(panicRecorder{}, CommandAttempt{})
	if ChatActor(map[string]any{}) != nil {
		t.Error("empty actor must be nil")
	}
}

type panicRecorder struct{}

func (panicRecorder) RecordActivity(ActivityInput) { panic("recorder") }
