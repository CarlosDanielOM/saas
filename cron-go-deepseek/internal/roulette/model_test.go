package roulette

import (
	"strings"
	"testing"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

func rouletteTestState(winnerAction string, hideAfter any) bson.M {
	label := "Premio ñandú 😀"
	draw := bson.M{
		"id":               "draw-1",
		"rouletteId":       "roulette-1",
		"startedAt":        int64(500),
		"endsAt":           float64(1500),
		"completedAt":      nil,
		"winner":           bson.M{"key": "copy-2", "itemId": "item-1", "label": label, "weight": int32(1), "copy": int32(2), "multiplier": int32(3)},
		"slots":            bson.A{bson.M{"key": "copy-1"}},
		"design":           "wheel",
		"cardSize":         "large",
		"colors":           bson.A{"#cbbaff"},
		"winnerAction":     winnerAction,
		"hideAfterSeconds": hideAfter,
	}
	return bson.M{
		"roulettes": bson.A{bson.M{
			"id":              "roulette-1",
			"alias":           "ruleta",
			"name":            label,
			"design":          "wheel",
			"cardSize":        "large",
			"colors":          bson.A{"#cbbaff"},
			"durationSeconds": int32(4),
			"settings":        bson.M{"insertion": "append", "duplicate": "separate", "shuffleBeforeDraw": false, "showOnStart": true, "hideAfterSeconds": nil, "winnerAction": winnerAction},
			"items": bson.A{bson.M{
				"id": "item-1", "label": label, "multiplier": int32(3), "weight": int32(1),
				"copies": bson.A{"copy-1", "copy-2", "copy-3"}, "action": "$(upper \"ñandú\")",
			}},
			"order": bson.A{"copy-1", "copy-2", "copy-3"},
		}},
		"activeId": "roulette-1",
		"visible":  true,
		"draw":     draw,
		"history":  bson.A{},
		"hideAt":   nil,
	}
}

func TestSettleCompletesDrawRemovesCopyHidesAndPreservesUTF8(t *testing.T) {
	state := rouletteTestState("remove-copy", int32(2))
	if Settle(state, 1499) {
		t.Fatal("future draw must not settle")
	}
	if !Settle(state, 1500) {
		t.Fatal("draw at endsAt must settle and set hideAt")
	}
	draw := doc.Map(state, "draw")
	if doc.Int(draw, "completedAt") != 1500 {
		t.Fatalf("completedAt = %#v", draw["completedAt"])
	}
	rouletteDoc := doc.Map(doc.Array(state, "roulettes")[0])
	item := doc.Map(doc.Array(rouletteDoc, "items")[0])
	copies := doc.Array(item, "copies")
	if len(copies) != 2 || copies[0] != "copy-1" || copies[1] != "copy-3" || doc.Int(item, "multiplier") != 2 {
		t.Fatalf("copies=%#v multiplier=%v", copies, item["multiplier"])
	}
	order := doc.Array(rouletteDoc, "order")
	if len(order) != 2 || order[0] != "copy-1" || order[1] != "copy-3" {
		t.Fatalf("order=%#v", order)
	}
	history := doc.Array(state, "history")
	if len(history) != 1 {
		t.Fatalf("history length = %d", len(history))
	}
	entry := doc.Map(history[0])
	if _, hasSlots := entry["slots"]; hasSlots {
		t.Fatal("history entry must omit slots")
	}
	if doc.String(entry, "winner", "label") != "Premio ñandú 😀" || !utf8.ValidString(doc.String(entry, "winner", "label")) {
		t.Fatalf("history winner label = %q", doc.String(entry, "winner", "label"))
	}
	if len(doc.Array(draw, "slots")) != 1 {
		t.Fatal("live draw must keep its frozen slots")
	}
	if doc.Int(state, "hideAt") != 3500 || !doc.Bool(state, "visible") {
		t.Fatalf("hideAt=%v visible=%v", state["hideAt"], state["visible"])
	}
	if Settle(state, 3499) {
		t.Fatal("hideAt boundary is exclusive before due")
	}
	if !Settle(state, 3500) {
		t.Fatal("hideAt must hide at boundary")
	}
	if doc.Bool(state, "visible") || state["hideAt"] != nil || len(doc.Array(state, "history")) != 1 {
		t.Fatalf("visible=%v hideAt=%#v history=%d", state["visible"], state["hideAt"], len(doc.Array(state, "history")))
	}
	if Settle(state, 3501) {
		t.Fatal("settled state must be idempotent")
	}
}

func TestSettleRemoveItemAndHistoryBound(t *testing.T) {
	state := rouletteTestState("remove-item", nil)
	existing := make(bson.A, 0, 100)
	for index := 0; index < 100; index++ {
		existing = append(existing, bson.M{"id": "old-" + strings.Repeat("ñ", index%3+1), "label": "viejo"})
	}
	state["history"] = existing
	if !Settle(state, 1500) {
		t.Fatal("remove-item draw must settle")
	}
	rouletteDoc := doc.Map(doc.Array(state, "roulettes")[0])
	if len(doc.Array(rouletteDoc, "items")) != 0 || len(doc.Array(rouletteDoc, "order")) != 0 {
		t.Fatalf("items=%#v order=%#v", rouletteDoc["items"], rouletteDoc["order"])
	}
	history := doc.Array(state, "history")
	if len(history) != 100 {
		t.Fatalf("history length = %d, want 100", len(history))
	}
	if doc.String(doc.Map(history[0]), "id") != "draw-1" ||
		doc.String(doc.Map(history[99]), "id") != "old-"+strings.Repeat("ñ", 98%3+1) {
		t.Fatalf("history head=%#v tail=%#v", doc.Map(history[0])["id"], doc.Map(history[99])["id"])
	}
	if !utf8.ValidString(doc.String(doc.Map(history[99]), "id")) {
		t.Fatal("multibyte history id was corrupted")
	}
	if state["hideAt"] != nil {
		t.Fatalf("hideAfterSeconds null must clear hideAt, got %#v", state["hideAt"])
	}
}

func TestSettleUsesStrictNullForCompletedAtAndStaleHide(t *testing.T) {
	state := rouletteTestState("keep", nil)
	draw := doc.Map(state, "draw")
	delete(draw, "completedAt")
	if Settle(state, 5000) {
		t.Fatal("missing completedAt is undefined, not null, and must not settle")
	}
	completed := rouletteTestState("keep", int32(1))
	completedDraw := doc.Map(completed, "draw")
	completedDraw["completedAt"] = int64(1500)
	if Settle(completed, 5000) {
		t.Fatal("already completed draw must not append history again")
	}
	stale := bson.M{"roulettes": bson.A{}, "activeId": nil, "visible": true, "draw": nil, "history": bson.A{}, "hideAt": int64(999999)}
	if Settle(stale, 1000) {
		t.Fatal("future hideAt must not settle")
	}
}

func TestActionDueUsesOnlyPendingActions(t *testing.T) {
	actions := []WinnerAction{
		{DrawID: "a", Status: ActionRunning, DueAt: 100},
		{DrawID: "b", Status: ActionPending, DueAt: 300},
		{DrawID: "c", Status: ActionPending, DueAt: 200},
		{DrawID: "d", Status: ActionDone, DueAt: 50},
	}
	due := ActionDue(actions)
	if due == nil || *due != 200 {
		t.Fatalf("due = %v", due)
	}
	if ActionDue([]WinnerAction{{Status: ActionFailed, DueAt: 1}}) != nil {
		t.Fatal("non-pending actions must yield nil")
	}
}
