package roulette

import (
	"fmt"
	"slices"
	"strconv"
)

// Action contains the fields accepted by the cron command language.
// An omitted update weight keeps the current value.
type Action struct {
	Operation, Reference, Name, Label, ItemID string
	Multiplier, Weight                        int
	Labels                                    []string
	Actor                                     *Actor
}

func (r *Wheel) drop(copies []string) {
	keys := make(map[string]bool, len(copies))
	for _, key := range copies {
		keys[key] = true
	}
	r.Order = slices.DeleteFunc(r.Order, func(key string) bool { return keys[key] })
}

func (r *Wheel) remove(i *Item) {
	r.drop(i.Copies)
	r.Items = slices.DeleteFunc(r.Items, func(item *Item) bool { return item == i })
}

func (r *Wheel) resize(i *Item, roll func(int) int) {
	if len(i.Copies) > i.Multiplier {
		r.drop(i.Copies[i.Multiplier:])
		i.Copies = i.Copies[:i.Multiplier]
	}
	for len(i.Copies) < i.Multiplier {
		key := id()
		i.Copies = append(i.Copies, key)
		pos := len(r.Order)
		if r.Settings.Insertion == "random" {
			pos = roll(pos + 1)
		}
		r.Order = slices.Insert(r.Order, pos, key)
	}
}

func (r *Wheel) newItem(label string, weight int) *Item {
	item := &Item{ID: id(), Label: label, Weight: Weight(weight), Action: new(string), Copies: []string{}}
	r.Items = append(r.Items, item)
	return item
}

func (r *Wheel) fill(labels []string, roll func(int) int) (string, error) {
	if len(labels) < 1 || len(labels) > 10000 {
		return "", Error("items must contain 1–10000 prizes")
	}
	for index, label := range labels {
		text, err := Text(label, "label", 120)
		if err != nil {
			return "", Error(fmt.Sprintf("Prize %d: %s", index+1, err))
		}
		labels[index] = text
	}
	if err := r.checkCapacity(len(labels)); err != nil {
		return "", err
	}
	r.Items = []*Item{}
	r.Order = []string{}
	byLabel := make(map[string]*Item)
	for _, label := range labels {
		i := byLabel[label]
		if i == nil {
			i = r.newItem(label, 1)
			if r.Settings.Duplicate == "increase" {
				byLabel[label] = i
			}
		}
		i.Multiplier++
		r.resize(i, roll)
	}
	return strconv.Itoa(len(labels)), nil
}

func (r *Wheel) edit(a Action, roll func(int) int) (string, error) {
	var item *Item
	if a.Operation != "add" {
		item = r.item(a.ItemID)
		if item == nil {
			return "", Error("Item not found")
		}
		if a.Operation == "remove" {
			r.remove(item)
			return item.ID, nil
		}
	}
	if a.Multiplier < 1 || a.Multiplier > 10000 {
		return "", Error("multiplier must be an integer between 1 and 10000")
	}
	if a.Operation == "add" {
		if r.Settings.Duplicate == "increase" {
			for _, v := range r.Items {
				if v.Label == a.Label {
					item = v
					break
				}
			}
		}
		if item == nil {
			item = r.newItem(a.Label, a.Weight)
		}
		if int(item.Weight) != a.Weight {
			return "", Error("Existing item has a different weight; update it explicitly")
		}
		item.Multiplier += a.Multiplier
	} else {
		item.Multiplier = a.Multiplier
		if a.Weight != 0 {
			item.Weight = Weight(a.Weight)
		}
	}
	if err := r.validate(); err != nil {
		return "", err
	}
	r.resize(item, roll)
	return item.ID, nil
}

// Changes apply to a private Mongo read. A refusal discards that read.
func (s *State) apply(a Action, now float64, roll func(int) int) (string, error) {
	switch a.Operation {
	case "create":
		return s.create(a.Reference, a.Name)
	case "show", "hide":
		if a.Operation == "show" {
			if _, err := s.Find(""); err != nil {
				return "", err
			}
		}
		s.Visible = a.Operation == "show"
		s.HideAt = nil
		return "", nil
	}
	r, err := s.Find(a.Reference)
	if err != nil {
		return "", err
	}
	switch a.Operation {
	case "add", "update", "remove":
		return r.edit(a, roll)
	}
	if s.spinning() {
		return "", Error("Roulette is spinning")
	}
	result := r.ID
	switch a.Operation {
	case "delete":
		s.Roulettes = slices.DeleteFunc(s.Roulettes, func(w *Wheel) bool { return w == r })
		if s.active(r) {
			s.ActiveID = nil
			s.Visible = false
			s.Draw = nil
			s.HideAt = nil
		}
	case "clear", "fill":
		if a.Operation == "clear" {
			r.Items = []*Item{}
			r.Order = []string{}
		} else {
			result, err = r.fill(a.Labels, roll)
			if err != nil {
				return "", err
			}
		}
		if s.active(r) {
			s.Draw = nil
			s.HideAt = nil
		}
	case "shuffle":
		shuffle(r.Order, roll)
	case "switch":
		s.ActiveID = &r.ID
		s.Draw = nil
		s.HideAt = nil
	case "start":
		return s.start(r, now, roll)
	default:
		return "", Error("Unknown roulette action")
	}
	return result, nil
}
