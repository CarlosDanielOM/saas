package roulette

import (
	"math"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

// EmptyState mirrors emptyState() from roulette/model.ts.
func EmptyState() bson.M {
	return bson.M{
		"roulettes": bson.A{},
		"activeId":  nil,
		"visible":   false,
		"draw":      nil,
		"history":   bson.A{},
		"hideAt":    nil,
	}
}

// DefaultChannelDocument is the document inserted by load() when a channel has
// no roulette_channels row yet, including Mongoose's actions/actionDueAt defaults.
func DefaultChannelDocument(channelID string) bson.M {
	return bson.M{
		"_id":         channelID,
		"revision":    int32(0),
		"state":       EmptyState(),
		"tokenHash":   nil,
		"dueAt":       nil,
		"receipts":    bson.A{},
		"actions":     bson.A{},
		"actionDueAt": nil,
	}
}

func mutableDocument(parent bson.M, key string) bson.M {
	if parent == nil {
		return nil
	}
	raw, ok := parent[key]
	if !ok || raw == nil {
		return nil
	}
	m := doc.Map(raw)
	if m == nil {
		return nil
	}
	parent[key] = m
	return m
}

func mutableArray(parent bson.M, key string) bson.A {
	if parent == nil {
		return nil
	}
	raw, ok := parent[key]
	if !ok || raw == nil {
		return nil
	}
	arr := doc.Array(raw)
	if arr == nil {
		return nil
	}
	parent[key] = arr
	return arr
}

func mutableArrayDocument(arr bson.A, index int) bson.M {
	if index < 0 || index >= len(arr) {
		return nil
	}
	m := doc.Map(arr[index])
	if m == nil {
		return nil
	}
	arr[index] = m
	return m
}

func findDocumentByStringKey(arr bson.A, key, want string) (bson.M, int) {
	for index, item := range arr {
		m := doc.Map(item)
		if m == nil {
			continue
		}
		value, ok := rawStringAt(m, key)
		if ok && value == want {
			arr[index] = m
			return m, index
		}
	}
	return nil, -1
}

func containsStrict(values []any, target any) bool {
	for _, value := range values {
		if jsStrictEqual(value, target) {
			return true
		}
	}
	return false
}

func filterNotEqual(values bson.A, target any) bson.A {
	out := make(bson.A, 0, len(values))
	for _, value := range values {
		if !jsStrictEqual(value, target) {
			out = append(out, value)
		}
	}
	return out
}

func removeItemFromRoulette(roulette bson.M, itemID string) {
	items := mutableArray(roulette, "items")
	if items == nil {
		return
	}
	var copies bson.A
	for _, rawItem := range items {
		m := doc.Map(rawItem)
		if m == nil {
			continue
		}
		id, ok := rawStringAt(m, "id")
		if ok && id == itemID {
			copies = doc.Array(m, "copies")
			break
		}
	}
	if order := mutableArray(roulette, "order"); order != nil {
		out := make(bson.A, 0, len(order))
		for _, key := range order {
			if !containsStrict(copies, key) {
				out = append(out, key)
			}
		}
		roulette["order"] = out
	}
	outItems := make(bson.A, 0, len(items))
	for _, rawItem := range items {
		m := doc.Map(rawItem)
		if m == nil {
			outItems = append(outItems, rawItem)
			continue
		}
		id, ok := rawStringAt(m, "id")
		if ok && id == itemID {
			continue
		}
		outItems = append(outItems, rawItem)
	}
	roulette["items"] = outItems
}

func removeWinningCopy(roulette, item bson.M, winnerKey string) {
	copies := doc.Array(item, "copies")
	if copies == nil {
		return
	}
	if !containsStrict(copies, winnerKey) {
		return
	}
	remaining := filterNotEqual(copies, winnerKey)
	item["copies"] = remaining
	item["multiplier"] = jsNumberBSON(float64(len(remaining)))
	if order := mutableArray(roulette, "order"); order != nil {
		roulette["order"] = filterNotEqual(order, winnerKey)
	}
	if len(remaining) == 0 {
		items := mutableArray(roulette, "items")
		if items == nil {
			return
		}
		itemID, ok := rawStringAt(item, "id")
		if !ok {
			return
		}
		outItems := make(bson.A, 0, len(items))
		for _, rawItem := range items {
			m := doc.Map(rawItem)
			if m == nil {
				outItems = append(outItems, rawItem)
				continue
			}
			id, hasID := rawStringAt(m, "id")
			if hasID && id == itemID {
				continue
			}
			outItems = append(outItems, rawItem)
		}
		roulette["items"] = outItems
	}
}

func settleDraw(state, draw bson.M) {
	rouletteID, _ := rawStringAt(draw, "rouletteId")
	winners := doc.Map(draw, "winner")
	winnerAction, _ := rawStringAt(draw, "winnerAction")

	if roulettes := mutableArray(state, "roulettes"); roulettes != nil && rouletteID != "" {
		if roulette, _ := findDocumentByStringKey(roulettes, "id", rouletteID); roulette != nil && winners != nil {
			itemID, _ := rawStringAt(winners, "itemId")
			winnerKey, _ := rawStringAt(winners, "key")
			if items := mutableArray(roulette, "items"); items != nil && itemID != "" {
				if item, _ := findDocumentByStringKey(items, "id", itemID); item != nil {
					switch winnerAction {
					case "remove-item":
						removeItemFromRoulette(roulette, itemID)
					case "remove-copy":
						if winnerKey != "" {
							removeWinningCopy(roulette, item, winnerKey)
						}
					}
				}
			}
		}
	}

	historyEntry := make(bson.M, len(draw))
	for key, value := range draw {
		if key == "slots" {
			continue
		}
		historyEntry[key] = value
	}
	history := mutableArray(state, "history")
	if history == nil {
		history = bson.A{}
	}
	nextHistory := make(bson.A, 0, min(100, len(history)+1))
	nextHistory = append(nextHistory, historyEntry)
	for index := 0; index < len(history) && len(nextHistory) < 100; index++ {
		nextHistory = append(nextHistory, history[index])
	}
	state["history"] = nextHistory

	hideAfterRaw, hasHideAfter := draw["hideAfterSeconds"]
	var hideAt any
	if hasHideAfter && hideAfterRaw == nil {
		hideAt = nil
	} else {
		endsAt := math.NaN()
		if raw, ok := draw["endsAt"]; ok {
			if value, valid := jsToNumber(raw); valid {
				endsAt = value
			}
		}
		hideAfter := math.NaN()
		if hasHideAfter {
			if value, valid := jsToNumber(hideAfterRaw); valid {
				hideAfter = value
			}
		}
		hideAt = jsNumberBSON(endsAt + hideAfter*1000)
	}
	state["hideAt"] = hideAt
}

// Settle mirrors settle(state, now) from roulette/model.ts. It completes a due
// draw, applies winner removal, records history without slots, sets hideAt and
// hides the overlay when due. The caller persists the state with its CAS.
func Settle(state bson.M, nowMs int64) bool {
	if state == nil {
		return false
	}
	changed := false
	if rawDraw, hasDraw := state["draw"]; hasDraw && rawDraw != nil {
		if draw := mutableDocument(state, "draw"); draw != nil {
			completed, hasCompleted := draw["completedAt"]
			if hasCompleted && completed == nil {
				endsAtRaw, hasEndsAt := draw["endsAt"]
				if hasEndsAt {
					if endsAt, valid := jsToNumber(endsAtRaw); valid && !math.IsNaN(endsAt) &&
						float64(nowMs) >= endsAt {
						draw["completedAt"] = endsAtRaw
						settleDraw(state, draw)
						changed = true
					}
				}
			}
		}
	}
	if hideRaw, ok := state["hideAt"]; ok && hideRaw != nil {
		if hideAt, valid := jsToNumber(hideRaw); valid && !math.IsNaN(hideAt) &&
			float64(nowMs) >= hideAt {
			state["visible"] = false
			state["hideAt"] = nil
			changed = true
		}
	}
	return changed
}

// DueAtForState mirrors due(state): a spinning draw is due at endsAt, otherwise
// the state is due at hideAt.
func DueAtForState(state bson.M) any {
	if state == nil {
		return nil
	}
	if draw := doc.Map(state, "draw"); draw != nil {
		if completed, ok := draw["completedAt"]; ok && completed == nil {
			if endsAt, exists := draw["endsAt"]; exists {
				return endsAt
			}
			return nil
		}
	}
	if hideAt, exists := state["hideAt"]; exists {
		return hideAt
	}
	return nil
}

// ActionDue mirrors service.actionDue for typed actions.
func ActionDue(actions []WinnerAction) *int64 {
	var earliest *int64
	for _, action := range actions {
		if action.Status != ActionPending {
			continue
		}
		due := action.DueAt
		if earliest == nil || due < *earliest {
			copied := due
			earliest = &copied
		}
	}
	return earliest
}

// actionDueRaw mirrors service.actionDue over raw BSON actions, preserving
// array order and BSON number encoding.
func actionDueRaw(actions bson.A) any {
	found := false
	earliest := math.Inf(1)
	nan := false
	for _, rawAction := range actions {
		action := doc.Map(rawAction)
		if action == nil {
			continue
		}
		status, ok := rawStringAt(action, "status")
		if !ok || status != string(ActionPending) {
			continue
		}
		found = true
		dueRaw, hasDue := action["dueAt"]
		if !hasDue {
			nan = true
			continue
		}
		due, valid := jsToNumber(dueRaw)
		if !valid || math.IsNaN(due) {
			nan = true
			continue
		}
		if due < earliest {
			earliest = due
		}
	}
	if !found {
		return nil
	}
	if nan {
		return jsNumberBSON(math.NaN())
	}
	return jsNumberBSON(earliest)
}
