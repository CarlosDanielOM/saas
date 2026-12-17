package functions

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/platform"
	roulettepkg "dimacron/internal/roulette"
)

func communityTestRouletteLookup(t *testing.T, name string) ast.Handler {
	t.Helper()
	registry := ast.NewRegistry()
	if err := registerCommunity(registry, Adapters{}); err != nil {
		t.Fatalf("registerCommunity: %v", err)
	}
	handler, _, ok := registry.Lookup(name)
	if !ok {
		t.Fatalf("%s not registered", name)
	}
	return handler
}

func TestCommunityRouletteRegistrationAndMetadata(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerCommunity(registry, Adapters{}); err != nil {
		t.Fatalf("registerCommunity: %v", err)
	}
	destructive := map[string]bool{"delete": true, "clear": true, "fill": true, "remove": true}
	explicitExamples := map[string][]string{
		"create": {`roulette.create polls "Poll tie-breaker"`},
		"delete": {"roulette.delete polls"},
		"clear":  {"roulette.clear polls"},
		"fill":   {"roulette.fill polls $(poll.tied)", `roulette.fill polls "Pizza" "Tacos"`},
		"add":    {`roulette.add giveaways "VIP for a day" 3 10`},
		"remove": {"roulette.remove giveaways item_id"},
		"update": {"roulette.update giveaways item_id 3 10"},
	}
	for _, def := range communityRouletteDefinitions() {
		meta, ok := registry.GetMetadata("roulette." + def.name)
		if !ok {
			t.Fatalf("roulette.%s missing", def.name)
		}
		if meta.Category != "roulette" || meta.PlanTier != "" || len(meta.Surfaces) != 0 {
			t.Fatalf("roulette.%s metadata = %+v", def.name, meta)
		}
		wantLevel := 7
		if def.name == "result" {
			wantLevel = 1
		}
		if meta.MinUserLevel != wantLevel {
			t.Fatalf("roulette.%s minUserLevel = %d, want %d", def.name, meta.MinUserLevel, wantLevel)
		}
		if meta.Destructive != destructive[def.name] {
			t.Fatalf("roulette.%s destructive = %v", def.name, meta.Destructive)
		}
		wantSyntax := "roulette." + def.name
		if def.syntax != "" {
			wantSyntax += " " + def.syntax
		}
		if meta.Syntax != wantSyntax {
			t.Fatalf("roulette.%s syntax = %q, want %q", def.name, meta.Syntax, wantSyntax)
		}
		if meta.Description != def.description {
			t.Fatalf("roulette.%s description = %q", def.name, meta.Description)
		}
		wantExamples := explicitExamples[def.name]
		if wantExamples == nil {
			wantExamples = []string{"roulette." + def.name}
			if def.min > 0 {
				wantExamples[0] += " giveaways"
			}
		}
		if len(meta.Examples) != len(wantExamples) {
			t.Fatalf("roulette.%s examples = %#v, want %#v", def.name, meta.Examples, wantExamples)
		}
		for index := range wantExamples {
			if meta.Examples[index] != wantExamples[index] {
				t.Fatalf("roulette.%s example %d = %q", def.name, index, meta.Examples[index])
			}
		}
		if len(meta.Keywords) != 5+len(def.keywords) {
			t.Fatalf("roulette.%s keywords = %#v", def.name, meta.Keywords)
		}
		base := []string{"roulette", "wheel", "reel", "ruleta", "sorteo"}
		for index, keyword := range base {
			if meta.Keywords[index] != keyword {
				t.Fatalf("roulette.%s keyword %d = %q", def.name, index, meta.Keywords[index])
			}
		}
		for index, keyword := range def.keywords {
			if meta.Keywords[5+index] != keyword {
				t.Fatalf("roulette.%s extra keyword %d = %q", def.name, index, meta.Keywords[5+index])
			}
		}
	}
	if err := registerCommunity(registry, Adapters{}); err == nil {
		t.Fatal("duplicate registerCommunity should fail")
	}
}

func TestCommunityRouletteHandlerUsageValidationAndStorageErrors(t *testing.T) {
	create := communityTestRouletteLookup(t, "roulette.create")
	result := communityTestRouletteLookup(t, "roulette.result")
	fill := communityTestRouletteLookup(t, "roulette.fill")
	add := communityTestRouletteLookup(t, "roulette.add")
	remove := communityTestRouletteLookup(t, "roulette.remove")
	update := communityTestRouletteLookup(t, "roulette.update")
	ctx := context.Background()

	c := ast.NewContext()
	c.BroadcasterID = "123"
	call := &ast.Call{Context: c, Env: &platform.Env{}}

	cases := []struct {
		name    string
		handler ast.Handler
		args    []ast.Value
		want    string
	}{
		{"create usage", create, nil, `Error: roulette.create: Usage: $(roulette.create roulette_id ["Name"])`},
		{"fill usage", fill, []ast.Value{"rueda"}, "Error: roulette.fill: Usage: $(roulette.fill roulette_id list)"},
		{"add usage", add, []ast.Value{"rueda"}, `Error: roulette.add: Usage: $(roulette.add roulette_id "item label" [multiplier] [weight])`},
		{"result too many", result, []ast.Value{"a", "b"}, "Error: roulette.result: Usage: $(roulette.result [roulette_id])"},
		{"fill empty list", fill, []ast.Value{"rueda", ""}, "Error: roulette.fill: the list is empty; give at least one prize"},
		{"add bad multiplier", add, []ast.Value{"rueda", "Premio", "0"}, "Error: roulette.add: multiplier must be an integer between 1 and 10000"},
		{"add decimal multiplier", add, []ast.Value{"rueda", "Premio", "1.5"}, "Error: roulette.add: multiplier must be an integer between 1 and 10000"},
		{"add bad weight", add, []ast.Value{"rueda", "Premio", "1", "0"}, "Error: roulette.add: weight must be an integer between 1 and 9007199254740991"},
		{"add duplicate label path", add, []ast.Value{nil, "Premio"}, "Error: roulette.add: roulette_id must contain 1–120 characters"},
		{"add label type", add, []ast.Value{"rueda", 42}, "Error: roulette.add: item label must contain 1–120 characters"},
		{"update bad multiplier", update, []ast.Value{"rueda", "item", "10001"}, "Error: roulette.update: multiplier must be an integer between 1 and 10000"},
		{"remove bad item", remove, []ast.Value{"rueda", ""}, "Error: roulette.remove: item_id must contain 1–120 characters"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			value, err := tc.handler(ctx, call, tc.args)
			if err != nil || value != tc.want {
				t.Fatalf("%s = %#v, %v; want %q", tc.name, value, err, tc.want)
			}
		})
	}

	emptyChannel := ast.NewContext()
	emptyCall := &ast.Call{Context: emptyChannel, Env: &platform.Env{}}
	value, err := result(ctx, emptyCall, nil)
	if err != nil || value != "Error: roulette.result: channel must contain 1–100 characters" {
		t.Fatalf("empty channel = %#v, %v", value, err)
	}
	value, err = result(ctx, call, nil)
	if err != nil || value != "Error: roulette.result: storage temporarily unavailable" {
		t.Fatalf("nil mongo = %#v, %v", value, err)
	}
	mongoErrCall := &ast.Call{Context: c, Env: communityTestMongoErrorEnv(errors.New("mongo down"))}
	value, err = result(ctx, mongoErrCall, []ast.Value{"rueda"})
	if err != nil || value != "Error: roulette.result: storage temporarily unavailable" {
		t.Fatalf("mongo error = %#v, %v", value, err)
	}
	if value, err := create(ctx, nil, nil); err != nil || value != "Error: roulette.create: storage temporarily unavailable" {
		t.Fatalf("nil call = %#v, %v", value, err)
	}
}

func TestCommunityRouletteFillLabels(t *testing.T) {
	cases := []struct {
		name   string
		values []ast.Value
		want   []string
	}{
		{"single string", []ast.Value{"solo"}, []string{"solo"}},
		{"quoted multibyte", []ast.Value{"Pizza", "Tacos ñandú 😀", " "}, []string{"Pizza", "Tacos ñandú 😀"}},
		{"string array", []ast.Value{[]string{"Ana", "Luis", ""}}, []string{"Ana", "Luis"}},
		{"json array text", []ast.Value{`["Uno", "Dos 😀"]`}, []string{"Uno", "Dos 😀"}},
		{"invalid json bracket label", []ast.Value{`[not json`}, []string{`[not json`}},
		{"empty json array", []ast.Value{`[]`}, nil},
		{"nested array values", []ast.Value{[]any{[]string{"a", "b"}, "c"}}, []string{"a", "b", "c"}},
		{"numbers", []ast.Value{[]any{float64(1), float64(2)}}, []string{"1", "2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := communityRouletteFillLabels(tc.values)
			if len(got) != len(tc.want) {
				t.Fatalf("fillLabels = %#v, want %#v", got, tc.want)
			}
			for index := range tc.want {
				if got[index] != tc.want[index] {
					t.Fatalf("fillLabels[%d] = %q, want %q", index, got[index], tc.want[index])
				}
			}
		})
	}
}

func TestCommunityRouletteModelValidationAndMultibyte(t *testing.T) {
	name := "Rueda ñandú 😀"
	r, err := communityRouletteCreate(map[string]any{"alias": "rueda", "name": name})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if doc.String(r, "name") != name || doc.String(r, "alias") != "rueda" ||
		doc.String(r, "design") != "wheel" || doc.String(r, "cardSize") != "large" {
		t.Fatalf("created roulette = %#v", r)
	}
	if colors := communityRouletteArray(r, "colors"); len(colors) != 4 {
		t.Fatalf("default colors = %#v", colors)
	}
	if _, err := communityRouletteCreate(map[string]any{"alias": "Bad Alias", "name": "x"}); err == nil ||
		!strings.Contains(err.Error(), "Alias must start with a lowercase letter") {
		t.Fatalf("invalid alias error = %v", err)
	}
	if _, err := communityRouletteCreate(map[string]any{"alias": "ok", "name": ""}); err == nil ||
		!strings.Contains(err.Error(), "name must contain 1–120 characters") {
		t.Fatalf("empty name error = %v", err)
	}
	if _, err := communityRouletteCreate(map[string]any{"alias": "ok", "name": "x", "unknown": true}); err == nil ||
		!strings.Contains(err.Error(), "Unknown roulette setting") {
		t.Fatalf("unknown key error = %v", err)
	}
	if _, err := communityRouletteCreate(map[string]any{"alias": "ok", "name": "x", "durationSeconds": float64(0)}); err == nil ||
		!strings.Contains(err.Error(), "durationSeconds must be an integer between 1 and 120") {
		t.Fatalf("duration error = %v", err)
	}
	configured, err := communityRouletteCreate(map[string]any{
		"alias": "cards", "name": "Cartas", "design": "cards", "cardSize": "small",
		"durationSeconds": float64(5), "colors": []string{"#aabbcc"},
		"settings": map[string]any{
			"shuffleBeforeDraw": true, "winnerAction": "remove-copy", "hideAfterSeconds": float64(3),
		},
	})
	if err != nil {
		t.Fatalf("configured create: %v", err)
	}
	if communityRouletteCapacity(configured) != 100 || doc.Float(configured, "durationSeconds") != 5 {
		t.Fatalf("configured = %#v", configured)
	}
	settings := communityRouletteSettings(configured)
	if !doc.Bool(settings, "shuffleBeforeDraw") || doc.String(settings, "winnerAction") != "remove-copy" ||
		doc.Float(settings, "hideAfterSeconds") != 3 {
		t.Fatalf("configured settings = %#v", settings)
	}
	if _, err := communityRouletteTextAny(strings.Repeat("ñ", 120), "field", 120); err != nil {
		t.Fatalf("120 multibyte runes rejected: %v", err)
	}
	if _, err := communityRouletteTextAny(strings.Repeat("ñ", 121), "field", 120); err == nil {
		t.Fatal("121 multibyte runes accepted")
	}
}

func TestCommunityRouletteModelActionsAndSettle(t *testing.T) {
	state := roulettepkg.EmptyState()
	now := int64(1_800_000_000_000)
	randZero := func(int64) int64 { return 0 }

	id, err := communityRouletteApply(state, communityRouletteAction{
		Operation: "create",
		Data:      map[string]any{"alias": "rueda", "name": "Rueda ñandú 😀"},
	}, now, nil, randZero)
	if err != nil || id == "" {
		t.Fatalf("create apply = %q, %v", id, err)
	}
	firstID, err := communityRouletteApply(state, communityRouletteAction{
		Operation: "add",
		Roulette:  communityTestStringPointer("rueda"),
		Data:      map[string]any{"label": "Premio ñandú 😀", "multiplier": int64(2), "weight": int64(3)},
	}, now, nil, randZero)
	if err != nil || firstID == "" {
		t.Fatalf("add apply = %q, %v", firstID, err)
	}
	secondID, err := communityRouletteApply(state, communityRouletteAction{
		Operation: "add",
		Roulette:  communityTestStringPointer("rueda"),
		Data:      map[string]any{"label": "Otro", "multiplier": int64(1), "weight": int64(1)},
	}, now, nil, randZero)
	if err != nil || secondID == "" {
		t.Fatalf("second add apply = %q, %v", secondID, err)
	}
	r, err := communityRouletteFind(state, communityTestStringPointer("rueda"))
	if err != nil {
		t.Fatalf("find roulette: %v", err)
	}
	if len(communityRouletteArray(r, "items")) != 2 || len(communityRouletteArray(r, "order")) != 3 {
		t.Fatalf("state after adds = %#v", r)
	}
	firstItem := communityRouletteFindItem(r, firstID)
	if firstItem == nil || doc.String(firstItem, "label") != "Premio ñandú 😀" ||
		doc.Float(firstItem, "multiplier") != 2 || doc.Float(firstItem, "weight") != 3 {
		t.Fatalf("first item = %#v", firstItem)
	}
	if _, err := communityRouletteApply(state, communityRouletteAction{
		Operation: "update",
		Roulette:  communityTestStringPointer("rueda"),
		ItemID:    firstID,
		Data:      map[string]any{"multiplier": int64(3), "weight": int64(5), "action": "$(upper ok)"},
	}, now, nil, randZero); err != nil {
		t.Fatalf("update apply: %v", err)
	}
	if doc.Float(firstItem, "multiplier") != 3 || doc.Float(firstItem, "weight") != 5 ||
		len(communityRouletteArray(firstItem, "copies")) != 3 {
		t.Fatalf("updated item = %#v", firstItem)
	}
	if err := communityRouletteCheckSources(communityRouletteAction{
		Operation: "update",
		Data:      map[string]any{"action": "$(unclosed"},
	}); err == nil || !strings.Contains(err.Error(), "Invalid AST syntax in item action") {
		t.Fatalf("invalid action source = %v", err)
	}
	if err := communityRouletteCheckSources(communityRouletteAction{
		Operation: "update",
		Data:      map[string]any{"action": "$(upper ok)"},
	}); err != nil {
		t.Fatalf("valid action source rejected: %v", err)
	}

	result, err := communityRouletteApply(state, communityRouletteAction{
		Operation: "import",
		Roulette:  communityTestStringPointer("rueda"),
		Data: map[string]any{
			"replace": true,
			"items": []any{
				map[string]any{"label": "A ñ"},
				map[string]any{"label": "B 😀", "action": "$(upper ok)"},
			},
		},
	}, now, nil, randZero)
	if err != nil || result != "2" {
		t.Fatalf("fill apply = %q, %v", result, err)
	}
	items := communityRouletteArray(r, "items")
	if len(items) != 2 || len(communityRouletteArray(r, "order")) != 2 {
		t.Fatalf("items after fill = %#v", items)
	}
	firstAfterFill := doc.Map(items[0])
	if doc.String(firstAfterFill, "label") != "A ñ" || doc.String(firstAfterFill, "action") != "" {
		t.Fatalf("first filled item = %#v", firstAfterFill)
	}
	if _, err := communityRouletteApply(state, communityRouletteAction{
		Operation: "configure",
		Roulette:  communityTestStringPointer("rueda"),
		Data: map[string]any{
			"durationSeconds": float64(1),
			"settings":        map[string]any{"winnerAction": "remove-copy", "hideAfterSeconds": float64(2)},
		},
	}, now, nil, randZero); err != nil {
		t.Fatalf("configure apply: %v", err)
	}
	if _, err := communityRouletteApply(state, communityRouletteAction{
		Operation: "start",
		Roulette:  communityTestStringPointer("rueda"),
	}, now, nil, randZero); err != nil {
		t.Fatalf("start apply: %v", err)
	}
	draw := doc.Map(state, "draw")
	if draw == nil || doc.Float(draw, "endsAt") != float64(now+1000) || draw["completedAt"] != nil {
		t.Fatalf("draw = %#v", draw)
	}
	winner := doc.Map(draw, "winner")
	if doc.String(winner, "label") != "A ñ" {
		t.Fatalf("winner = %#v", winner)
	}
	if state["visible"] != true {
		t.Fatalf("visible after start = %#v", state["visible"])
	}
	for _, op := range []string{"configure", "clear", "delete", "fill", "shuffle", "switch"} {
		action := communityRouletteAction{Operation: op, Roulette: communityTestStringPointer("rueda")}
		if op == "fill" {
			// The AST function maps fill to a replacing import action.
			action.Operation = "import"
			action.Data = map[string]any{"replace": true, "items": []any{map[string]any{"label": "C"}}}
		}
		if op == "configure" {
			action.Data = map[string]any{"durationSeconds": float64(2)}
		}
		if _, err := communityRouletteApply(state, action, now+1, nil, randZero); err == nil ||
			!strings.Contains(err.Error(), "Roulette is spinning") {
			t.Fatalf("%s while spinning error = %v", op, err)
		}
	}
	if _, err := communityRouletteApply(state, communityRouletteAction{
		Operation: "fill",
		Roulette:  communityTestStringPointer("rueda"),
	}, now+1, nil, randZero); err == nil || !strings.Contains(err.Error(), "Unknown roulette action") {
		t.Fatalf("unknown fill operation error = %v", err)
	}
	if _, err := communityRouletteApply(state, communityRouletteAction{
		Operation: "add",
		Roulette:  communityTestStringPointer("rueda"),
		Data:      map[string]any{"label": "Late ñandú"},
	}, now+2, nil, randZero); err != nil {
		t.Fatalf("add while spinning should work: %v", err)
	}

	// Winner actions are reserved once with the frozen actor and draw identity.
	actions, err := communityRouletteAppendWinnerAction(state, bson.A{}, &communityRouletteActor{
		UserID: "42", UserLogin: "viewer", UserDisplayName: "Viewer ñ", Argument: "arg 😀",
	})
	if err != nil {
		// The first slot has no action; only the filler has one, so select a fresh start.
		t.Fatalf("append winner action: %v", err)
	}
	if len(actions) != 0 {
		t.Fatalf("winner without action produced action: %#v", actions)
	}
	// Put an action on the first slot via update before a later start.
	firstNow := communityRouletteFindItem(r, doc.String(winner, "itemId"))
	if _, err := communityRouletteUpdateItem(r, doc.String(firstNow, "id"), map[string]any{"action": "$(upper ok)"}, randZero); err != nil {
		t.Fatalf("set winner action: %v", err)
	}
	if _, err := communityRouletteApply(state, communityRouletteAction{
		Operation: "start",
		Roulette:  communityTestStringPointer("rueda"),
	}, now+3, nil, randZero); err == nil || !strings.Contains(err.Error(), "spinning") {
		t.Fatalf("start while spinning error = %v", err)
	}
	settleNow := now + 1002
	if !roulettepkg.Settle(state, settleNow) {
		t.Fatal("settle did not complete the due draw")
	}
	if doc.Int(draw, "completedAt") == 0 {
		t.Fatalf("completedAt after settle = %#v", draw["completedAt"])
	}
	history := communityRouletteArray(state, "history")
	if len(history) != 1 {
		t.Fatalf("history = %#v", history)
	}
	entry := doc.Map(history[0])
	if _, hasSlots := entry["slots"]; hasSlots {
		t.Fatalf("history kept slots: %#v", entry)
	}
	// remove-copy removed exactly the winning copy from the first item.
	firstAfterSettle := communityRouletteFindItem(r, doc.String(firstNow, "id"))
	if len(communityRouletteArray(firstAfterSettle, "copies")) != 0 {
		t.Fatalf("winning copy not removed: %#v", firstAfterSettle)
	}
	if !roulettepkg.Settle(state, now+1002+2000) || state["visible"] != false || state["hideAt"] != nil {
		t.Fatalf("hide settle state visible=%#v hideAt=%#v", state["visible"], state["hideAt"])
	}

	// Clear empties without deleting; delete removes the roulette and resets active.
	if _, err := communityRouletteApply(state, communityRouletteAction{
		Operation: "clear", Roulette: communityTestStringPointer("rueda"),
	}, settleNow+3000, nil, randZero); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if len(communityRouletteArray(r, "items")) != 0 || len(communityRouletteArray(r, "order")) != 0 {
		t.Fatalf("clear left items: %#v", r)
	}
	if _, err := communityRouletteApply(state, communityRouletteAction{
		Operation: "delete", Roulette: communityTestStringPointer("rueda"),
	}, settleNow+3001, nil, randZero); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(communityRouletteArray(state, "roulettes")) != 0 || state["activeId"] != nil {
		t.Fatalf("delete state = %#v", state)
	}
	if _, err := communityRouletteFind(state, communityTestStringPointer("rueda")); err == nil {
		t.Fatal("deleted roulette still found")
	}

	// Duplicate aliases fail the commit alias check.
	dupState := roulettepkg.EmptyState()
	for _, alias := range []string{"same", "same"} {
		if _, err := communityRouletteApply(dupState, communityRouletteAction{
			Operation: "create",
			Data:      map[string]any{"alias": alias, "name": alias},
		}, now, nil, randZero); err != nil {
			t.Fatalf("create duplicate fixture: %v", err)
		}
	}
	if err := communityRouletteCheckAliases(dupState); err == nil || !strings.Contains(err.Error(), "Alias already exists") {
		t.Fatalf("alias conflict = %v", err)
	}
}

func TestCommunityRouletteHelpersReceiptsActionsAndNumberBounds(t *testing.T) {
	if got := communityRouletteHandlerNumber(" 12 "); got != 12 {
		t.Fatalf("handler number = %v", got)
	}
	if got := communityRouletteHandlerNumber("1e3"); got != 1000 {
		t.Fatalf("handler exponent = %v", got)
	}
	if !math.IsNaN(communityRouletteHandlerNumber("nope")) {
		t.Fatalf("handler invalid number = %v", communityRouletteHandlerNumber("nope"))
	}
	if _, err := communityRouletteIntegerNumber(math.NaN(), "field", 1, 10); err == nil {
		t.Fatal("NaN integer accepted")
	}
	if _, err := communityRouletteIntegerNumber(1.5, "field", 1, 10); err == nil {
		t.Fatal("fractional integer accepted")
	}
	if got, err := communityRouletteIntegerNumber(10, "field", 1, 10); err != nil || got != 10 {
		t.Fatalf("bound integer = %d, %v", got, err)
	}

	receipts := bson.A{
		bson.M{"key": "old", "at": int64(0)},
		bson.M{"key": "new", "at": int64(1_800_000_000_000)},
		bson.M{"key": "missing"},
	}
	filtered := communityRouletteFilterReceipts(receipts, 1_800_000_000_500)
	if len(filtered) != 1 || doc.String(doc.Map(filtered[0]), "key") != "new" {
		t.Fatalf("filtered receipts = %#v", filtered)
	}
	actions := bson.A{
		bson.M{"status": "pending", "dueAt": int64(50)},
		bson.M{"status": "done", "dueAt": int64(10)},
		bson.M{"status": "pending", "dueAt": int64(30)},
		bson.M{"status": "running", "dueAt": int64(5)},
	}
	if due := communityRouletteActionDueRaw(actions); doc.Float(map[string]any{"due": due}, "due") != 30 {
		t.Fatalf("action due = %#v", due)
	}
	onlyDone := bson.A{bson.M{"status": "done", "dueAt": int64(1)}}
	if due := communityRouletteActionDueRaw(onlyDone); due != nil {
		t.Fatalf("action due without pending = %#v", due)
	}
	retained := communityRouletteRetainActions(bson.A{
		bson.M{"status": "pending", "drawId": "p1"},
		bson.M{"status": "done", "drawId": "d1"},
		bson.M{"status": "running", "drawId": "r1"},
	})
	if len(retained) != 3 || doc.String(doc.Map(retained[0]), "drawId") != "d1" ||
		doc.String(doc.Map(retained[1]), "drawId") != "p1" || doc.String(doc.Map(retained[2]), "drawId") != "r1" {
		t.Fatalf("retained actions = %#v", retained)
	}
	if got := communityRouletteJSNumber(4); got != int32(4) {
		t.Fatalf("JS small integer = %#v", got)
	}
	if got := communityRouletteJSNumber(1e12); got != float64(1e12) {
		t.Fatalf("JS large number = %#v", got)
	}
}

func communityTestStringPointer(value string) *string {
	return &value
}
