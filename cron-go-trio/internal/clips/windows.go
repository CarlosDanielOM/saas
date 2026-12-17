package clips

import (
	"cmp"
	"errors"
	"math"
	"slices"
	"strings"

	"dimacron/internal/doc"
)

type window struct{ start, duration, lo, hi float64 }

func audioWindow(core, total float64) window {
	start := max(0, core-15)
	return window{start, min(total, core+315) - start, core - start, min(total, core+300) - start}
}

// Field order is part of the parsed checkpoint format.
type candidate struct {
	Start      float64 `json:"startSeconds"`
	Payoff     float64 `json:"payoffSeconds"`
	End        float64 `json:"endSeconds"`
	Reason     string  `json:"reason"`
	Confidence float64 `json:"confidence"`
}
type verdict struct {
	Approved bool    `json:"approved"`
	Why      string  `json:"why"`
	Start    float64 `json:"startSeconds"`
	End      float64 `json:"endSeconds"`
	Title    string  `json:"title,omitempty"`
}

func (c candidate) shift(offset float64) candidate {
	c.Start += offset
	c.Payoff += offset
	c.End += offset
	return c
}

func (c candidate) review(total float64) (float64, float64, candidate) {
	start := max(0, math.Floor(c.Start-8))
	return start, min(total, math.Ceil(c.End+8)) - start, c.shift(-start)
}

func duplicate(a, b candidate) bool {
	return min(a.End, b.End)-max(a.Start, b.Start) > min(a.End-a.Start, b.End-b.Start)/2
}
func shortlist(all []candidate, total float64) []candidate {
	slices.SortStableFunc(all, func(a, b candidate) int {
		if v := cmp.Compare(b.Confidence, a.Confidence); v != 0 {
			return v
		}
		return cmp.Compare(a.Start, b.Start)
	})
	selected := []candidate{}
	for _, c := range all {
		if slices.ContainsFunc(selected, func(other candidate) bool { return math.Abs(c.Payoff-other.Payoff) < 8 || duplicate(c, other) }) {
			continue
		}
		selected = append(selected, c)
		if float64(len(selected)) >= math.Ceil(total/900) {
			break
		}
	}
	return selected
}

func display(v any, field string) string {
	return doc.LimitRunes(strings.Join(strings.FieldsFunc(doc.String(v, field), doc.IsJSSpace), " "), 500)
}

var invalid = errors.New("invalid clip response")

func keep(item any) (bool, error) {
	switch strings.ToLower(display(item, "decision")) {
	case "keep":
		return true, nil
	case "reject", "near miss", "near-miss", "near_miss":
		return false, nil
	}
	return false, invalid
}

func number(item any, key string) float64 {
	v, ok := doc.Get(item, key).(float64)
	if !ok || !doc.IsFinite(v) {
		return math.NaN()
	}
	return v
}
func parseCut(item any, duration float64, video bool) (candidate, error) {
	start, payoff, end := number(item, "start"), number(item, "payoff"), number(item, "end")
	if end == math.Ceil(duration) {
		end = duration
	}
	if !(start >= 0 && start <= payoff && payoff < end && end <= duration && end-start >= 5 && end-start <= 60) || video && payoff > end-1 {
		return candidate{}, invalid
	}
	return candidate{Start: start, Payoff: payoff, End: end}, nil
}

func parseAudio(v any, w window) ([]candidate, error) {
	moments, ok := doc.Get(v, "moments").([]any)
	if !ok {
		return nil, invalid
	}
	out := []candidate{}
	for _, m := range moments {
		accepted, err := keep(m)
		if err != nil {
			return nil, err
		}
		if !accepted {
			continue
		}
		// Ignore context owned by an adjacent core before validating its cut.
		payoff := number(m, "payoff")
		if payoff >= 0 && payoff < w.duration && (payoff < w.lo || payoff >= w.hi) {
			continue
		}
		c, err := parseCut(m, w.duration, false)
		if err != nil {
			return nil, err
		}
		c.Reason = cmp.Or(display(m, "title"), display(m, "reason"))
		c.Confidence = number(m, "score") / 100
		if c.Reason == "" || !(c.Confidence >= 0 && c.Confidence <= 1) {
			return nil, invalid
		}
		out = append(out, c)
	}
	return out, nil
}
func parseVideo(v any, duration float64, c candidate) (verdict, error) {
	approved, err := keep(v)
	if err != nil {
		return verdict{}, err
	}
	if approved {
		c, err = parseCut(v, duration, true)
		if err != nil {
			return verdict{}, err
		}
	}
	why := display(v, "reason")
	if why == "" {
		return verdict{}, invalid
	}
	return verdict{approved, why, c.Start, c.End, display(v, "title")}, nil
}
