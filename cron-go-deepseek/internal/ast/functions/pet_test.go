package functions

import (
	"context"
	"errors"
	"strings"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

func TestCommunityPetRegistrationAndMetadata(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerCommunity(registry, Adapters{}); err != nil {
		t.Fatalf("registerCommunity: %v", err)
	}
	for _, tc := range []struct {
		name     string
		syntax   string
		keyword  string
		example  string
		descPart string
	}{
		{"pet.talk", "pet.talk text", "talk", "pet.talk Hello chat!", "without an LLM"},
		{"pet.ask", "pet.ask prompt", "ask", "pet.ask Welcome our new follower!", "Asks the pet personality"},
	} {
		meta, ok := registry.GetMetadata(tc.name)
		if !ok {
			t.Fatalf("%s not registered", tc.name)
		}
		if meta.Category != "pet" || meta.PlanTier != ast.PlanPremium || meta.MinUserLevel != 1 {
			t.Fatalf("%s metadata = %+v", tc.name, meta)
		}
		if meta.Syntax != tc.syntax {
			t.Fatalf("%s syntax = %q", tc.name, meta.Syntax)
		}
		if !strings.Contains(meta.Description, "Requires a configured command or Twitch event action.") ||
			!strings.Contains(meta.Description, tc.descPart) {
			t.Fatalf("%s description = %q", tc.name, meta.Description)
		}
		if len(meta.Surfaces) != 1 || meta.Surfaces[0] != "authoring" {
			t.Fatalf("%s surfaces = %#v", tc.name, meta.Surfaces)
		}
		if len(meta.Examples) != 1 || meta.Examples[0] != tc.example {
			t.Fatalf("%s examples = %#v", tc.name, meta.Examples)
		}
		if len(meta.Keywords) != 4 || meta.Keywords[0] != "pet" || meta.Keywords[1] != "mascota" ||
			meta.Keywords[2] != "speech" || meta.Keywords[3] != tc.keyword {
			t.Fatalf("%s keywords = %#v", tc.name, meta.Keywords)
		}
		if meta.Destructive {
			t.Fatalf("%s marked destructive", tc.name)
		}
	}
}

func TestCommunityPetHandlerContextAndTextValidation(t *testing.T) {
	handler, _, ok := func() (ast.Handler, ast.FunctionMeta, bool) {
		r := ast.NewRegistry()
		if err := registerCommunity(r, Adapters{}); err != nil {
			t.Fatalf("registerCommunity: %v", err)
		}
		h, m, found := r.Lookup("pet.talk")
		return h, m, found
	}()
	if !ok {
		t.Fatal("pet.talk missing")
	}
	ctx := context.Background()

	contextCases := []struct {
		name   string
		mutate func(*ast.Context)
	}{
		{"enforce permissions", func(c *ast.Context) { c.EnforceFunctionPermissions = true }},
		{"missing authorization", func(c *ast.Context) { c.Authorization = nil }},
		{"llm origin", func(c *ast.Context) { c.Authorization.Origin = "llm" }},
		{"timer depth", func(c *ast.Context) { c.TimerDepth = 1 }},
		{"wrong platform", func(c *ast.Context) { c.Platform = "kick" }},
		{"no effect", func(c *ast.Context) { c.EffectContext = nil }},
	}
	for _, tc := range contextCases {
		t.Run(tc.name, func(t *testing.T) {
			c := communityTestContext("123")
			c.EffectContext = communityTestEffect("123", "chat-command", "message-1", "2026-12-17T12:00:00Z", "77", "Viewer")
			tc.mutate(c)
			value, err := handler(ctx, &ast.Call{Context: c, Env: &platform.Env{}}, nil)
			if err != nil || value != "Error: pet_context_required" {
				t.Fatalf("%s = %#v, %v", tc.name, value, err)
			}
		})
	}

	validContext := func() *ast.Context {
		c := communityTestContext("990031")
		c.EffectContext = communityTestEffect("990031", "chat-command", "message-2", "2026-12-17T12:00:00Z", "77", "Viewer", "moderator")
		return c
	}
	c := validContext()
	value, err := handler(ctx, &ast.Call{Context: c, Env: &platform.Env{}}, nil)
	if err != nil || value != "Error: invalid_pet_text" {
		t.Fatalf("empty argument text = %#v, %v", value, err)
	}
	value, err = handler(ctx, &ast.Call{Context: c, Env: &platform.Env{}}, []ast.Value{"   "})
	if err != nil || value != "Error: invalid_pet_text" {
		t.Fatalf("blank text = %#v, %v", value, err)
	}
	value, err = handler(ctx, &ast.Call{Context: c, Env: &platform.Env{}}, []ast.Value{strings.Repeat("ñ", 2001)})
	if err != nil || value != "Error: invalid_pet_text" {
		t.Fatalf("2001-rune text = %#v, %v", value, err)
	}
	value, err = handler(ctx, &ast.Call{Context: c, Env: &platform.Env{}}, []ast.Value{strings.Repeat("ñ", 2000)})
	if err != nil || value != "Error: pet_admission_failed" {
		t.Fatalf("2000-rune text = %#v, %v", value, err)
	}
	c2 := validContext()
	c2.Argument = "argumento ñandú"
	value, err = handler(ctx, &ast.Call{Context: c2, Env: &platform.Env{}}, nil)
	if err != nil || value != "Error: pet_admission_failed" {
		t.Fatalf("argument fallback = %#v, %v", value, err)
	}
	value, err = handler(ctx, &ast.Call{Context: c, Env: &platform.Env{}}, []ast.Value{"hola", "mundo"})
	if err != nil || value != "Error: pet_admission_failed" {
		t.Fatalf("join args = %#v, %v", value, err)
	}

	// Mongo provider errors are mapped to the baseline generic admission failure.
	value, err = handler(ctx, &ast.Call{Context: c, Env: communityTestMongoErrorEnv(errors.New("mongo down"))}, []ast.Value{"hola"})
	if err != nil || value != "Error: pet_admission_failed" {
		t.Fatalf("mongo error = %#v, %v", value, err)
	}
	value, err = handler(ctx, &ast.Call{Context: c, Env: &platform.Env{Mongo: &communityTestMongo{}}}, []ast.Value{"hola"})
	if err != nil || value != "Error: pet_admission_failed" {
		t.Fatalf("nil database = %#v, %v", value, err)
	}
}

func TestCommunityPetAdmissionValidationAndErrors(t *testing.T) {
	valid := communityPetInput{
		ChannelID: "990031",
		Operation: "talk",
		Text:      "hola ñandú",
		ActionKey: "pet:v1:abc",
		Origin: communityPetOrigin{
			Kind:       "chat-command",
			ID:         "message-1",
			OccurredAt: "2026-12-17T12:00:00Z",
		},
		Actor: communityPetActor{UserID: "77", DisplayName: "Viewer"},
	}
	if err := communityPetAdmitValidForTest(valid); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := communityPetAdmit(ctx, nil, valid); err == nil {
		t.Fatal("nil env admission succeeded")
	} else if communityPetErrorCode(err) == "invalid_origin" {
		t.Fatalf("valid input rejected: %v", err)
	}

	badInputs := []communityPetInput{
		func() communityPetInput { v := valid; v.ChannelID = "abc"; return v }(),
		func() communityPetInput { v := valid; v.Operation = "scream"; return v }(),
		func() communityPetInput { v := valid; v.Text = strings.Repeat("ñ", 2001); return v }(),
		func() communityPetInput { v := valid; v.Origin.Kind = "other"; return v }(),
		func() communityPetInput { v := valid; v.Origin.ID = " "; return v }(),
		func() communityPetInput { v := valid; v.Origin.OccurredAt = "not-a-date"; return v }(),
		func() communityPetInput { v := valid; v.ActionKey = ""; return v }(),
		func() communityPetInput { v := valid; v.Actor.UserID = ""; return v }(),
		func() communityPetInput { v := valid; v.Actor.DisplayName = strings.Repeat("ñ", 101); return v }(),
	}
	for index, input := range badInputs {
		_, err := communityPetAdmit(ctx, &platform.Env{}, input)
		if err == nil || communityPetErrorCode(err) != "invalid_origin" {
			t.Fatalf("bad input %d = %v (%q)", index, err, communityPetErrorCode(err))
		}
	}
	if got := communityPetErrorCode(communityPetFail("pet_source_disabled", 403)); got != "pet_source_disabled" {
		t.Fatalf("error code = %q", got)
	}
	if got := communityPetErrorCode(communityPetFail("Bad-Code", 400)); got != "pet_admission_failed" {
		t.Fatalf("invalid code = %q", got)
	}
	if got := communityPetErrorCode(errors.New("raw")); got != "pet_admission_failed" {
		t.Fatalf("raw error code = %q", got)
	}
}

func communityPetAdmitValidForTest(input communityPetInput) error {
	return communityPetValidateInput(input)
}

func TestCommunityPetEmoteNamesAndPayloadHash(t *testing.T) {
	eventData := map[string]any{
		"message": map[string]any{
			"fragments": []any{
				map[string]any{"type": "text", "text": "hola "},
				map[string]any{"type": "emote", "text": "ñandú 😀"},
				map[string]any{"type": "emote", "text": "Kappa"},
				map[string]any{"type": "emote", "text": 42},
			},
		},
	}
	names := communityPetEmoteNamesFromEventData(eventData)
	if len(names) != 2 || names[0] != "ñandú 😀" || names[1] != "Kappa" {
		t.Fatalf("emote names = %#v", names)
	}
	if names := communityPetEmoteNamesFromEventData(map[string]any{}); names != nil {
		t.Fatalf("missing fragments = %#v", names)
	}
	empty := communityPetEmoteNamesFromEventData(map[string]any{"message": map[string]any{"fragments": []any{}}})
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty fragments = %#v", empty)
	}

	cleaned := communityPetCleanEmoteNames([]string{"Kappa", "Kappa", " ", "", strings.Repeat("ñ", 101), strings.Repeat("ñ", 100)})
	if len(cleaned) != 2 || cleaned[0] != "Kappa" || cleaned[1] != strings.Repeat("ñ", 100) {
		t.Fatalf("clean emote names = %#v", cleaned)
	}
	if got := communityPetCleanEmoteNames([]string{" ", strings.Repeat("x", 101)}); got != nil {
		t.Fatalf("all filtered = %#v", got)
	}

	base := communityPetInput{
		ChannelID: "990031",
		Operation: "talk",
		Text:      "hola ñandú 😀",
		ActionKey: "pet:v1:abc",
		Origin: communityPetOrigin{
			Kind:       "chat-command",
			ID:         "message-1",
			OccurredAt: "2026-12-17T12:00:00Z",
			SessionID:  "session-1",
		},
		Actor: communityPetActor{
			UserID:      "77",
			DisplayName: "Viewer",
			Chat: &communityPetActorChat{
				Login:   "viewer",
				Message: "!pet hola ñandú 😀",
				Badges:  []communityPetBadge{{SetID: "moderator", ID: "1", Info: ""}},
			},
		},
	}
	hash := communityPetPayloadHash(base, false)
	if len(hash) != 64 {
		t.Fatalf("payload hash length = %d", len(hash))
	}
	if hash != communityPetPayloadHash(base, false) {
		t.Fatal("payload hash is not deterministic")
	}
	changed := base
	changed.Text = "hola ñandú 😀!"
	if communityPetPayloadHash(changed, false) == hash {
		t.Fatal("payload hash ignored changed multibyte text")
	}
	if communityPetPayloadHash(base, true) == hash {
		t.Fatal("desktop session id did not change payload hash")
	}
	desktop := base
	desktop.Origin.Kind = "oauth_desktop"
	if communityPetPayloadHash(desktop, false) == communityPetPayloadHash(desktop, true) {
		t.Fatal("desktop payload hash omitted sessionId")
	}
}
