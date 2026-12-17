// Package roulette owns the channel document shared by AST commands and
// both deadline workers. A spin captures its full presentation and prize.
package roulette

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const MaxSafe = 1<<53 - 1

type Error string

func (e Error) Error() string { return string(e) }

func Text(value any, field string, limit int) (string, error) {
	s, _ := value.(string)
	s = doc.TrimSpace(s)
	if s == "" || doc.RuneCount(s) > limit {
		return "", Error(fmt.Sprintf("%s must contain 1–%d characters", field, limit))
	}
	return s, nil
}

func id() string { return strings.ReplaceAll(doc.NewUUID(), "-", "") }
func ticket(total int) int {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(total)))
	if err != nil {
		panic("roulette: random source unavailable")
	}
	return int(v.Int64())
}

// The Node writer uses BSON int32 for small weights and double above it.
type Weight int

func (w Weight) MarshalBSONValue() (byte, []byte, error) {
	t, b, err := bson.MarshalValue(doc.NumberValue(float64(w)))
	return byte(t), b, err
}

type State struct {
	Roulettes []*Wheel `bson:"roulettes" json:"roulettes"`
	ActiveID  *string  `bson:"activeId" json:"activeId"`
	Visible   bool     `bson:"visible" json:"visible"`
	Draw      *Draw    `bson:"draw" json:"draw"`
	History   []Draw   `bson:"history" json:"history"`
	HideAt    *float64 `bson:"hideAt" json:"hideAt"`
}

type Wheel struct {
	ID       string   `bson:"id" json:"id"`
	Alias    string   `bson:"alias" json:"alias"`
	Name     string   `bson:"name" json:"name"`
	Design   string   `bson:"design" json:"design"`
	CardSize string   `bson:"cardSize" json:"cardSize"`
	Colors   []string `bson:"colors" json:"colors"`
	Duration int      `bson:"durationSeconds" json:"durationSeconds"`
	Settings Settings `bson:"settings" json:"settings"`
	Items    []*Item  `bson:"items" json:"items"`
	Order    []string `bson:"order" json:"order"`
}

type Settings struct {
	Insertion    string `bson:"insertion" json:"insertion"`
	Duplicate    string `bson:"duplicate" json:"duplicate"`
	Shuffle      bool   `bson:"shuffleBeforeDraw" json:"shuffleBeforeDraw"`
	Show         bool   `bson:"showOnStart" json:"showOnStart"`
	HideAfter    *int   `bson:"hideAfterSeconds" json:"hideAfterSeconds"`
	WinnerAction string `bson:"winnerAction" json:"winnerAction"`
}

type Item struct {
	ID         string   `bson:"id" json:"id"`
	Label      string   `bson:"label" json:"label"`
	Multiplier int      `bson:"multiplier" json:"multiplier"`
	Weight     Weight   `bson:"weight" json:"weight"`
	Copies     []string `bson:"copies" json:"copies"`
	Action     *string  `bson:"action,omitempty" json:"action,omitempty"`
}

type Slot struct {
	Key        string `bson:"key" json:"key"`
	ItemID     string `bson:"itemId" json:"itemId"`
	Label      string `bson:"label" json:"label"`
	Weight     Weight `bson:"weight" json:"weight"`
	Copy       int    `bson:"copy" json:"copy"`
	Multiplier int    `bson:"multiplier" json:"multiplier"`
}

type Draw struct {
	ID           string   `bson:"id" json:"id"`
	RouletteID   string   `bson:"rouletteId" json:"rouletteId"`
	StartedAt    float64  `bson:"startedAt" json:"startedAt"`
	EndsAt       float64  `bson:"endsAt" json:"endsAt"`
	CompletedAt  *float64 `bson:"completedAt" json:"completedAt"`
	Winner       Slot     `bson:"winner" json:"winner"`
	Slots        []Slot   `bson:"slots,omitempty" json:"slots,omitempty"`
	Design       string   `bson:"design" json:"design"`
	CardSize     string   `bson:"cardSize" json:"cardSize"`
	Colors       []string `bson:"colors" json:"colors"`
	WinnerAction string   `bson:"winnerAction" json:"winnerAction"`
	HideAfter    *int     `bson:"hideAfterSeconds" json:"hideAfterSeconds"`
}

var aliasPattern = regexp.MustCompile("^[a-z][a-z0-9_-]*$")

func (s *State) create(alias, name string) (string, error) {
	if len(s.Roulettes) >= 20 {
		return "", Error("A channel supports up to 20 saved roulettes")
	}
	var err error
	name, err = Text(name, "name", 120)
	if err != nil {
		return "", err
	}
	alias, err = Text(alias, "alias", 40)
	if err != nil {
		return "", err
	}
	if !aliasPattern.MatchString(alias) {
		return "", Error("Alias must start with a lowercase letter and use letters, numbers, _ or -")
	}
	r := &Wheel{
		ID: id(), Alias: alias, Name: name, Design: "wheel", CardSize: "large",
		Colors: []string{"#cbbaff", "#f4c968", "#ec9baf", "#a5d5c2"}, Duration: 4,
		Settings: Settings{Insertion: "append", Duplicate: "separate", Show: true, WinnerAction: "keep"},
		Items:    []*Item{}, Order: []string{},
	}
	s.Roulettes = append(s.Roulettes, r)
	if s.ActiveID == nil {
		s.ActiveID = &r.ID
	}
	return r.ID, nil
}

func (s *State) active(r *Wheel) bool { return s.ActiveID != nil && *s.ActiveID == r.ID }
func (s *State) Find(reference string) (*Wheel, error) {
	for _, r := range s.Roulettes {
		if (reference == "" && s.active(r)) || (reference != "" && (r.ID == reference || r.Alias == reference)) {
			return r, nil
		}
	}
	return nil, Error("Roulette not found in this channel")
}

func (r *Wheel) item(key string) *Item {
	for _, item := range r.Items {
		if item.ID == key {
			return item
		}
	}
	return nil
}

func (r *Wheel) capacity() int {
	switch r.Design {
	case "reel":
		return 60
	case "elimination":
		return 100
	case "cards":
		return map[string]int{"large": 50, "medium": 75, "small": 100}[r.CardSize]
	}
	return 10000
}

func (r *Wheel) checkCapacity(count int) error {
	if count > r.capacity() {
		return Error(fmt.Sprintf("This design supports %d copies; requested %d", r.capacity(), count))
	}
	return nil
}

func (r *Wheel) validate() error {
	count := 0
	for _, i := range r.Items {
		count += i.Multiplier
	}
	if err := r.checkCapacity(count); err != nil {
		return err
	}
	remaining := MaxSafe
	for _, i := range r.Items {
		if i.Multiplier < 1 || i.Weight < 1 || int(i.Weight) > remaining/i.Multiplier {
			return Error("Total weight exceeds the safe integer limit")
		}
		remaining -= int(i.Weight) * i.Multiplier
	}
	return nil
}

func shuffle(order []string, roll func(int) int) {
	for i := len(order) - 1; i > 0; i-- {
		j := roll(i + 1)
		order[i], order[j] = order[j], order[i]
	}
}

func (s *State) start(r *Wheel, now float64, roll func(int) int) (string, error) {
	if err := r.validate(); err != nil {
		return "", err
	}
	if len(r.Order) == 0 {
		return "", Error("Add an item before starting")
	}
	if r.Settings.Shuffle {
		shuffle(r.Order, roll)
	}
	keys := make(map[string]Slot, len(r.Order))
	for _, i := range r.Items {
		for j, key := range i.Copies {
			keys[key] = Slot{key, i.ID, i.Label, i.Weight, j + 1, i.Multiplier}
		}
	}
	slots := make([]Slot, len(r.Order))
	total := 0
	for j, key := range r.Order {
		slot, ok := keys[key]
		if !ok {
			return "", Error("Invalid roulette order")
		}
		slots[j] = slot
		total += int(slot.Weight)
	}
	n := roll(total)
	var winner Slot
	for _, slot := range slots {
		n -= int(slot.Weight)
		if n < 0 {
			winner = slot
			break
		}
	}
	s.ActiveID = &r.ID
	if r.Settings.Show {
		s.Visible = true
	}
	s.HideAt = nil
	s.Draw = &Draw{
		ID: id(), RouletteID: r.ID, StartedAt: now, EndsAt: now + float64(1000*r.Duration),
		Winner: winner, Slots: slots, Design: r.Design, CardSize: r.CardSize, Colors: slices.Clone(r.Colors),
		WinnerAction: r.Settings.WinnerAction, HideAfter: r.Settings.HideAfter,
	}
	return s.Draw.ID, nil
}

func (s *State) spinning() bool { return s.Draw != nil && s.Draw.CompletedAt == nil }
func (s *State) due() *float64 {
	if s.spinning() {
		return &s.Draw.EndsAt
	}
	return s.HideAt
}

func (s *State) settle(now float64) bool {
	d := s.Draw
	changed := false
	if s.spinning() && now >= d.EndsAt {
		d.CompletedAt = &d.EndsAt
		for _, r := range s.Roulettes {
			if r.ID != d.RouletteID {
				continue
			}
			i := r.item(d.Winner.ItemID)
			if i == nil {
				break
			}
			switch d.WinnerAction {
			case "remove-item":
				r.remove(i)
			case "remove-copy":
				if j := slices.Index(i.Copies, d.Winner.Key); j >= 0 {
					i.Copies = slices.Delete(i.Copies, j, j+1)
					i.Multiplier = len(i.Copies)
					r.drop([]string{d.Winner.Key})
					if i.Multiplier == 0 {
						r.remove(i)
					}
				}
			}
			break
		}
		result := *d
		result.Slots = nil
		s.History = append([]Draw{result}, s.History[:min(99, len(s.History))]...)
		s.HideAt = nil
		if d.HideAfter != nil {
			v := d.EndsAt + float64(*d.HideAfter*1000)
			s.HideAt = &v
		}
		changed = true
	}
	if s.HideAt != nil && now >= *s.HideAt {
		s.Visible = false
		s.HideAt = nil
		changed = true
	}
	return changed
}
