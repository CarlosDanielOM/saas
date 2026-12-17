package ast

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

func TestParseIdentityAccountFields(t *testing.T) {
	for _, tc := range []struct {
		id, login, wantID, wantLogin string
	}{
		{"01234567890123456789", "Z_23456789012345678901234", "01234567890123456789", "z_23456789012345678901234"},
		{"0", "_", "0", "_"},
		{"123456789012345678901", "Viewer", "", "viewer"},
		{"123", "abcdefghijklmnopqrstuvwxyz", "123", ""},
		{"１２", "Kate", "", ""},
		{" 123", "viewer ", "", ""},
		{"12\n", "a-b", "", ""},
	} {
		raw := &AuthorizationIdentity{Level: 7.9, Tags: []string{"mod", "unknown", "mod"}, UserID: tc.id, Login: tc.login}
		want := NewIdentity(7, []string{"mod"}, tc.wantID, tc.wantLogin)
		if got := ParseIdentity(raw, 3); !reflect.DeepEqual(got, want) {
			t.Errorf("%+v => %+v, want %+v", raw, got, want)
		}
	}
	for level, want := range map[float64]int{math.MaxFloat64: 10, -5: 1, math.Inf(1): 3} {
		if got := ParseIdentity(&AuthorizationIdentity{Level: level}, 3); got.Level != want {
			t.Errorf("level %v => %d, want %d", level, got.Level, want)
		}
	}
}

func TestReferenceAuthorizationIgnoresSyntheticChatter(t *testing.T) {
	te := newTestEngine(t, Options{})
	for _, tc := range []struct {
		raw  string
		want Identity
	}{
		{`{"level":7,"tags":["mod"],"userId":"12","login":"Real_Name"}`, NewIdentity(7, []string{"mod"}, "12", "real_name")},
		{`{"level":"10","tags":[true,"vip","fake"],"userId":12,"login":"Valid"}`, NewIdentity(3, []string{"vip"}, "", "valid")},
		{`{"tags":"mod","userId":"12","login":true}`, NewIdentity(3, nil, "12", "")},
		{`{"LEVEL":10,"Tags":["broadcaster"],"UserID":"42","Login":"owner"}`, NewIdentity(3, nil, "", "")},
		{`null`, NewIdentity(3, nil, "", "")},
		{`"mod"`, NewIdentity(3, nil, "", "")},
	} {
		ec := timerContext()
		ec.UserID, ec.UserLogin, ec.UserLevel = "42", "owner", 3
		ec.EventData = map[string]any{"badges": []any{map[string]any{"set_id": "moderator"}}}
		if err := json.Unmarshal([]byte(`{"origin":"llm","identity":`+tc.raw+`}`), &ec.Authorization); err != nil {
			t.Fatal(err)
		}
		te.run(t, "#(protected)", ec)
		refs := ec.Run.TakeReferences()
		if len(refs) != 1 || refs[0].Authorization.Origin != "llm" || !reflect.DeepEqual(refs[0].Authorization.Identity, tc.want) ||
			refs[0].EventData["chatter_user_id"] != "42" || refs[0].EventData["chatter_user_login"] != "owner" {
			t.Errorf("%s => %+v", tc.raw, refs)
		}
		ec.SkipFunctionPermissions = true
		if got := ResolveReferenceAuthorization(ec); got.Origin != "authored" || !reflect.DeepEqual(got.Identity, BroadcasterIdentity()) {
			t.Errorf("authored reference retained caller: %+v", got)
		}
	}
}

// Exercise the boundary to the command handler with a single named exclusion.
// As with a negated user rule, an unknown account cannot pass.
type namedExclusion struct {
	calls []CommandReferenceRequest
}

func (gate *namedExclusion) ExecuteReference(_ context.Context, req CommandReferenceRequest) (ReferenceResult, error) {
	gate.calls = append(gate.calls, req)
	if id := req.Authorization.Identity.UserID; id == "" || id == "12" {
		return ReferenceResult{Type: "permission_denied", Error: true}, nil
	}
	return ReferenceResult{Type: "success", Message: "permitted"}, nil
}

func TestTimerReferenceNamedExclusion(t *testing.T) {
	te := newTestEngine(t, Options{})
	base := func(_ context.Context, sc SpecialContext) (*ExecutionContext, error) {
		return NewSpecialContext(sc, SpecialDeps{}, nil), nil
	}
	for _, tc := range []struct {
		rawID, wantID string
		sends         int
	}{
		{`"12"`, "12", 0},
		{`"13"`, "13", 1},
		{`" 13"`, "", 0},
		{`13`, "", 0},
		{`null`, "", 0},
	} {
		job, err := DecodeTimerJob(`{"version":1,"id":"timer","dueAt":1000,"expiresAt":601000,
			"body":{"type":"root","children":[{"type":"commandRef","commandName":"protected","args":[]}]},
			"context":{"broadcasterId":"42","userId":"99","userLogin":"other","userDisplayName":"Other",
			"userPlan":"free","userLevel":1,"enforceFunctionPermissions":true,
			"authorization":{"origin":"llm","auditOrigin":"oauth_desktop","identity":{"level":7,"tags":["mod"],"userId":` + tc.rawID + `,"login":"Viewer_1"}},
			"count":0,"platform":"twitch","scopeType":"command","scopeName":"outer","scopeAliases":[],
			"commandName":"outer","commandId":"x","commandRefBudget":{"remaining":50},"visitedCommands":[],
			"commandResponses":[],"variables":[],"arrays":[],"loopVars":[],"timerDepth":1}}`)
		if err != nil {
			t.Fatal(err)
		}
		chat, gate := &chatLog{}, &namedExclusion{}
		if err := ExecuteTimerJob(t.Context(), te.Engine, job, base, &Delivery{Execute: gate, Send: chat}); err != nil {
			t.Fatal(err)
		}
		if len(gate.calls) != 1 || len(chat.texts) != tc.sends {
			t.Fatalf("id %s: calls %+v, sent %q", tc.rawID, gate.calls, chat.texts)
		}
		req := gate.calls[0]
		want := NewIdentity(7, []string{"mod"}, tc.wantID, "viewer_1")
		if req.Authorization.Origin != "llm" || !reflect.DeepEqual(req.Authorization.Identity, want) || req.EventData["chatter_user_id"] != "99" {
			t.Errorf("id %s: %+v", tc.rawID, req)
		}
	}
}

func TestEnforcedTimerWithoutIdentityUsesSavedFallback(t *testing.T) {
	base := NewSpecialContext(SpecialContext{ChannelID: "42"}, SpecialDeps{}, nil)
	ec := timerContext()
	ec.UserLevel = 3
	for _, auth := range []string{`null`, `{"origin":"llm","identity":{"level":"9","userId":"bad"}}`} {
		if err := json.Unmarshal([]byte(auth), &ec.Authorization); err != nil {
			t.Fatal(err)
		}
		payload, err := EncodeTimerJob(NewTimerJob("j", 0, 1, Root(), ec))
		if err != nil {
			t.Fatal(err)
		}
		job, err := DecodeTimerJob(payload)
		if err != nil {
			t.Fatal(err)
		}
		got := ResolveReferenceAuthorization(RestoreTimerContext(base, job.Context))
		if got.Origin != "llm" || !reflect.DeepEqual(got.Identity, NewIdentity(3, nil, "", "")) {
			t.Errorf("borrowed base authority: %+v", got)
		}
	}
}
