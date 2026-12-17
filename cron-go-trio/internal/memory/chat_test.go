package memory

import (
	"context"
	"slices"
	"testing"

	"dimacron/internal/qdrant"
)

type windowProbe struct {
	counts, scrolls int
}

func (p *windowProbe) Count(_ context.Context, col string, r qdrant.CountRequest) (int64, error) {
	if col != qdrant.ChatLogsCollection || !r.Exact || r.Filter.Must[0].Match.Value != "17" {
		panic("missing channel filter")
	}
	p.counts++
	if p.counts == 1 {
		return 201, nil
	}
	switch *r.Filter.Must[1].Range.Gte {
	case 100:
		return 100, nil
	case 130:
		return 1, nil
	case 210:
		return 100, nil
	}
	return 0, nil
}

func (p *windowProbe) Scroll(_ context.Context, _ string, r qdrant.ScrollRequest) (qdrant.ScrollResult, error) {
	p.scrolls++
	start := int(*r.Filter.Must[1].Range.Gte)
	if start == 210 {
		if r.OrderBy.Direction != "desc" || *r.Filter.Must[1].Range.Lte != 219 {
			panic("missing newest slice")
		}
	} else if r.OrderBy.Direction != "asc" {
		panic("expected oldest first")
	}
	var out qdrant.ScrollResult
	for i := range r.Limit {
		ts := start + i
		if start == 210 {
			ts = 219 - i
		}
		out.Points = append(out.Points, qdrant.Point{Payload: map[string]any{"channel_id": "17", "message": "  🪷  ", "timestamp": ts}})
	}
	out.Points = append(out.Points, qdrant.Point{Payload: map[string]any{"channel_id": "foreign", "message": "wrong", "timestamp": 100}})
	return out, nil
}

func TestWindowSlicesAndSampling(t *testing.T) {
	if !slices.Equal(quotas([]int{100, 1, 100}, 12), []int{6, 1, 5}) {
		t.Fatal("quiet share not redistributed")
	}
	q := &windowProbe{}
	rows, err := chatWindow(t.Context(), q, "17", 100, 219, 12)
	if err != nil || len(rows) != 12 || rows[0].Timestamp != 100 || rows[11].Timestamp != 219 || rows[6].Message != "🪷" || q.counts != 13 || q.scrolls != 3 {
		t.Fatal(rows, err, q)
	}
	sampled := sampleChat(rows, 6)
	if len(sampled) != 6 || sampled[0].Timestamp != 100 || sampled[3].Timestamp != 130 {
		t.Fatal(sampled)
	}
}
