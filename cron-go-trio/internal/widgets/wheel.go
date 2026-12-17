package widgets

import (
	"errors"
	"sort"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type wheelItem struct {
	id             string
	copies, weight int
}

func tuning(config bson.M, id string) wheelItem {
	row := doc.Map(doc.Map(config, "perkTuning")[id])
	if row == nil {
		return wheelItem{id, 1, 1}
	}
	return wheelItem{id, int(doc.Int(row, "copies")), int(doc.Int(row, "weight"))}
}

func idSet(ids []any) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[doc.String(id)] = true
	}
	return set
}

func enabledPerks(config bson.M, role string) []string {
	excluded := idSet(doc.Array(config, "excludedIds"))
	var out []string
	for _, id := range perks[role] {
		if !excluded[id] {
			out = append(out, id)
		}
	}
	return out
}

// Mini wheels replace their members on the main wheel. A Bits event may
// empty a wheel between the main result and its spin, so rebuild both.
func pool(state bson.M, role, wheel string) ([]wheelItem, string) {
	config := doc.Map(state, "config")
	drawn := idSet(doc.Array(state, "run.perkIds"))
	var options []string
	for _, id := range enabledPerks(config, role) {
		if !drawn[id] {
			options = append(options, id)
		}
	}
	inside := map[string]bool{}
	var wheels, inner, main []wheelItem
	for _, w := range doc.Array(config, "subWheels") {
		if doc.String(w, "role") != role {
			continue
		}
		id := doc.String(w, "id")
		members := idSet(doc.Array(w, "perkIds"))
		available := false
		for _, perk := range options {
			if members[perk] {
				inside[perk] = true
				available = true
				if wheel == id {
					inner = append(inner, tuning(config, perk))
				}
			}
		}
		if available {
			wheels = append(wheels, wheelItem{"wheel:" + id, int(doc.Int(w, "copies")), int(doc.Int(w, "weight"))})
		}
	}
	if len(inner) > 0 {
		return inner, wheel
	}
	for _, perk := range options {
		if !inside[perk] {
			main = append(main, tuning(config, perk))
		}
	}
	return append(main, wheels...), ""
}

func draw(state bson.M, role, wheel string, now float64, pick choose) error {
	items, wheel := pool(state, role, wheel)
	if len(items) == 0 {
		return errors.New("Select more entries before starting")
	}
	type slot struct {
		at     float64
		id     string
		weight int
	}
	var slots []slot
	total := 0
	for i, item := range items {
		if item.copies < 1 || item.copies > 5 || item.weight < 1 || item.weight > 10 {
			return errors.New("invalid widget perk tuning")
		}
		for j := 0; j < item.copies; j++ {
			at := (float64(j) + (float64(i)+0.5)/float64(len(items))) / float64(item.copies)
			slots = append(slots, slot{at, item.id, item.weight})
			total += item.weight
		}
	}
	sort.SliceStable(slots, func(i, j int) bool { return slots[i].at < slots[j].at })
	ticket := pick(total)
	ids := make(bson.A, len(slots))
	for i, s := range slots {
		ids[i] = s.id
	}
	winner := 0
	for ticket >= slots[winner].weight {
		ticket -= slots[winner].weight
		winner++
	}
	end := now + doc.Float(state, "config.spinSeconds")*1000
	spin := bson.M{"id": doc.NewUUID(), "kind": "perk", "design": "wheel", "itemId": ids[winner], "poolIds": ids, "slot": winner, "startedAt": now, "endsAt": end}
	if wheel != "" {
		spin["wheelId"] = wheel
	}
	doc.Map(state, "run")["draw"] = spin
	phase(state, "perk-spin", end)
	return nil
}
