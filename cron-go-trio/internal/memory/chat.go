package memory

import (
	"context"
	"math"
	"sort"

	"dimacron/internal/doc"
	"dimacron/internal/qdrant"
)

type chatMessage struct {
	Username  string `json:"username"`
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp"`
	userID    string
}

type windowReader interface {
	Count(context.Context, string, qdrant.CountRequest) (int64, error)
	Scroll(context.Context, string, qdrant.ScrollRequest) (qdrant.ScrollResult, error)
}

func windowFilter(ch string, start, end int64, inclusive bool) *qdrant.Filter {
	lo, hi := float64(start), float64(end)
	interval := &qdrant.Range{Gte: &lo}
	if inclusive {
		interval.Lte = &hi
	} else {
		interval.Lt = &hi
	}
	return &qdrant.Filter{Must: []qdrant.Condition{{Key: "channel_id", Match: &qdrant.Match{Value: ch}}, {Key: "timestamp", Range: interval}}}
}

// Redistribute unused shares from quiet slices without losing the stream's end.
func quotas(counts []int, remaining int) []int {
	out := make([]int, len(counts))
	for remaining > 0 {
		open := 0
		for i, n := range counts {
			if n > out[i] {
				open++
			}
		}
		if open == 0 {
			break
		}
		share := max(1, remaining/open)
		for i, n := range counts {
			give := min(share, n-out[i], remaining)
			remaining -= give
			out[i] += give
		}
	}
	return out
}

func chatWindow(ctx context.Context, q windowReader, ch string, from, to int64, limit int) ([]chatMessage, error) {
	limit = max(1, min(1440, limit))
	if from <= 0 || from > to || ch == "" {
		return nil, nil
	}
	count := func(f *qdrant.Filter) (int, error) {
		n, err := q.Count(ctx, qdrant.ChatLogsCollection, qdrant.CountRequest{Filter: f, Exact: true})
		return int(n), err
	}
	all := windowFilter(ch, from, to, true)
	total, err := count(all)
	if err != nil || total == 0 {
		return []chatMessage{}, err
	}
	filters := []*qdrant.Filter{all}
	limits := []int{limit}
	newest := -1
	if total > limit {
		span := to - from + 1
		size := min(12, limit, int(span))
		filters = make([]*qdrant.Filter, size)
		counts := make([]int, size)
		for i := range size {
			start := from + span*int64(i)/int64(size)
			end := from + span*int64(i+1)/int64(size)
			filters[i] = windowFilter(ch, start, min(to, end), i == size-1)
			counts[i], err = count(filters[i])
			if err != nil {
				return nil, err
			}
		}
		limits = quotas(counts, limit)
		for i, n := range limits {
			if n > 0 {
				newest = i
			}
		}
	}
	items := make([]chatMessage, 0, limit)
	for i, f := range filters {
		if limits[i] == 0 {
			continue
		}
		direction := "asc"
		if i == newest {
			direction = "desc"
		}
		res, err := q.Scroll(ctx, qdrant.ChatLogsCollection, qdrant.ScrollRequest{
			Filter: f,
			Limit:  limits[i],
			OrderBy: &qdrant.OrderBy{Key: "timestamp",
				Direction: direction},
			WithPayload: true,
			WithVector:  false,
		})
		if err != nil {
			return nil, err
		}
		for _, p := range res.Points {
			data := p.Payload
			ts := int64(math.Floor(doc.Number(data["timestamp"])))
			msg := doc.Trimmed(data, "message")
			if msg == "" || doc.Trimmed(data, "channel_id") != ch || ts < from || ts > to {
				continue
			}
			items = append(items, chatMessage{first(doc.String(data, "username"), "unknown"), msg, ts, first(doc.String(data, "user_id"), "unknown")})
		}
	}
	sortChat(items)
	return items[:min(len(items), limit)], nil
}

func sortChat(items []chatMessage) {
	sort.SliceStable(items, func(i, j int) bool { return items[i].Timestamp < items[j].Timestamp })
}

func sampleChat(items []chatMessage, limit int) []chatMessage {
	if len(items) <= limit {
		return items
	}
	sampled := make([]chatMessage, 0, limit)
	for i := range 3 {
		bucket := items[len(items)*i/3 : len(items)*(i+1)/3]
		step := max(1, len(bucket)/max(1, limit/3))
		for j := 0; j < len(bucket) && len(sampled) < limit; j += step {
			sampled = append(sampled, bucket[j])
		}
	}
	sampled = append(sampled, items[len(items)-(limit-len(sampled)):]...)
	seen := map[chatMessage]bool{}
	out := sampled[:0]
	for _, m := range sampled {
		k := m
		k.Username = ""
		if !seen[k] {
			out = append(out, m)
			seen[k] = true
		}
	}
	sortChat(out)
	return out
}
