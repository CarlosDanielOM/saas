package memory

import (
	"context"
	"sort"
	"strings"

	"dimacron/internal/doc"
)

// ChatWindowParams mirrors IChatWindowParams (after plan-tier limit choice).
type ChatWindowParams struct {
	ChannelID string
	FromUnix  int64
	ToUnix    int64
	Limit     int64
}

// ChatWindowResult mirrors IChatWindowResult.
type ChatWindowResult struct {
	Error   bool
	Message string
	Items   []ChatMessageItem
	Total   int64
}

// ChatWindowClient isolates count/scroll for offline tests.
type ChatWindowClient interface {
	CountPoints(ctx context.Context, collection string, filter any, exact bool) (int64, error)
	ScrollPoints(ctx context.Context, collection string, request map[string]any) ([]map[string]any, error)
}

// WindowSlice is one inclusive/exclusive timestamp range.
type WindowSlice struct {
	Gte int64
	Lt  *int64
	Lte *int64
}

func windowFilter(channelID string, gte int64, lt, lte *int64) map[string]any {
	rangeMap := map[string]any{"gte": gte}
	if lt != nil {
		rangeMap["lt"] = *lt
	}
	if lte != nil {
		rangeMap["lte"] = *lte
	}
	return map[string]any{
		"must": []any{
			map[string]any{"key": "channel_id", "match": map[string]any{"value": channelID}},
			map[string]any{"key": "timestamp", "range": rangeMap},
		},
	}
}

func sliceFilter(channelID string, slice WindowSlice) map[string]any {
	return windowFilter(channelID, slice.Gte, slice.Lt, slice.Lte)
}

func sliceInclusiveFilter(channelID string, fromUnix, toUnix int64) map[string]any {
	return windowFilter(channelID, fromUnix, nil, &toUnix)
}

func scrollOrdered(ctx context.Context, client ChatWindowClient, channelID string, slice WindowSlice, limit int64, newest bool) ([]map[string]any, error) {
	if limit <= 0 {
		return []map[string]any{}, nil
	}
	direction := "asc"
	if newest {
		direction = "desc"
	}
	request := map[string]any{
		"filter": sliceFilter(channelID, slice),
		"order_by": map[string]any{
			"key":       "timestamp",
			"direction": direction,
		},
		"limit":        limit,
		"with_payload": true,
		"with_vector":  false,
	}
	return client.ScrollPoints(ctx, QdrantChatLogsCollection, request)
}

// PlanWindowSlices splits [from, to] inclusive into up to 12 equal slices.
func PlanWindowSlices(fromUnix, toUnix, limit int64) []WindowSlice {
	span := toUnix - fromUnix + 1
	count := limit
	if count > ChatWindowMaxSlices {
		count = ChatWindowMaxSlices
	}
	if count > span {
		count = span
	}
	if count < 1 {
		count = 1
	}
	slices := make([]WindowSlice, 0, count)
	for index := int64(0); index < count; index++ {
		gte := fromUnix + (span*index)/count
		end := fromUnix + (span*(index+1))/count
		if index == count-1 {
			to := toUnix
			slices = append(slices, WindowSlice{Gte: gte, Lte: &to})
		} else {
			exclusive := end
			slices = append(slices, WindowSlice{Gte: gte, Lt: &exclusive})
		}
	}
	return slices
}

// AllocateSliceQuotas shares limit across slices, letting quiet slices hand
// their unused share to busier ones.
func AllocateSliceQuotas(counts []int64, limit int64) []int64 {
	quotas := make([]int64, len(counts))
	remaining := limit
	if remaining < 0 {
		remaining = 0
	}
	open := make([]int, 0, len(counts))
	for index, count := range counts {
		if count > 0 {
			open = append(open, index)
		}
	}
	for remaining > 0 && len(open) > 0 {
		share := remaining / int64(len(open))
		if share < 1 {
			share = 1
		}
		for _, index := range open {
			give := share
			if available := counts[index] - quotas[index]; give > available {
				give = available
			}
			if give > remaining {
				give = remaining
			}
			quotas[index] += give
			remaining -= give
			if remaining == 0 {
				break
			}
		}
		next := make([]int, 0, len(open))
		for _, index := range open {
			if quotas[index] < counts[index] {
				next = append(next, index)
			}
		}
		if len(next) == len(open) {
			progress := false
			for _, index := range open {
				if quotas[index] > 0 && counts[index] > quotas[index] {
					progress = true
					break
				}
			}
			if !progress {
				break
			}
		}
		open = next
	}
	return quotas
}

func parseChatPoint(point map[string]any) *ChatMessageItem {
	payload := doc.Map(point, "payload")
	if payload == nil {
		payload = map[string]any{}
	}
	message := strings.TrimSpace(jsStringOrEmpty(doc.Get(payload, "message")))
	channelID := strings.TrimSpace(jsStringOrEmpty(doc.Get(payload, "channel_id")))
	timestamp := NormalizeTimestamp(doc.Get(payload, "timestamp"))
	if message == "" || channelID == "" || timestamp <= 0 {
		return nil
	}
	username := "unknown"
	if value := doc.Get(payload, "username"); JSTruthy(value) {
		username = jsStringValue(value)
	}
	userID := "unknown"
	if value := doc.Get(payload, "user_id"); JSTruthy(value) {
		userID = jsStringValue(value)
	}
	language := ""
	if value := doc.Get(payload, "language"); JSTruthy(value) {
		language = jsStringValue(value)
	}
	return &ChatMessageItem{
		ChannelID: channelID,
		Username:  username,
		UserID:    userID,
		Message:   message,
		Timestamp: timestamp,
		Language:  language,
	}
}

// RetrieveChannelChatWindow mirrors retrieveChannelChatWindow.
func RetrieveChannelChatWindow(ctx context.Context, client ChatWindowClient, params ChatWindowParams) ChatWindowResult {
	channelID := strings.TrimSpace(params.ChannelID)
	fromUnix := params.FromUnix
	toUnix := params.ToUnix
	limit := params.Limit
	if limit < 1 {
		limit = 1
	}
	if limit > ChatWindowMaxFetchLimit {
		limit = ChatWindowMaxFetchLimit
	}
	if channelID == "" || fromUnix <= 0 || toUnix <= 0 || fromUnix > toUnix {
		return ChatWindowResult{
			Error:   true,
			Message: "Invalid chat window parameters",
			Items:   []ChatMessageItem{},
		}
	}
	if client == nil {
		return ChatWindowResult{Error: true, Message: "Failed to retrieve chat window context", Items: []ChatMessageItem{}}
	}
	fullFilter := sliceInclusiveFilter(channelID, fromUnix, toUnix)
	total, err := client.CountPoints(ctx, QdrantChatLogsCollection, fullFilter, true)
	if err != nil {
		return ChatWindowResult{Error: true, Message: "Failed to retrieve chat window context", Items: []ChatMessageItem{}}
	}
	points := make([]map[string]any, 0)
	if total == 0 {
		points = []map[string]any{}
	} else if total <= limit {
		slice := WindowSlice{Gte: fromUnix, Lte: &toUnix}
		points, err = scrollOrdered(ctx, client, channelID, slice, limit, false)
		if err != nil {
			return ChatWindowResult{Error: true, Message: "Failed to retrieve chat window context", Items: []ChatMessageItem{}}
		}
	} else {
		slices := PlanWindowSlices(fromUnix, toUnix, limit)
		counts := make([]int64, len(slices))
		for index, slice := range slices {
			count, countErr := client.CountPoints(ctx, QdrantChatLogsCollection, sliceFilter(channelID, slice), true)
			if countErr != nil {
				return ChatWindowResult{Error: true, Message: "Failed to retrieve chat window context", Items: []ChatMessageItem{}}
			}
			counts[index] = count
		}
		quotas := AllocateSliceQuotas(counts, limit)
		lastPopulated := int64(-1)
		for index, quota := range quotas {
			if quota > 0 {
				lastPopulated = int64(index)
			}
		}
		for index, slice := range slices {
			slicePoints, scrollErr := scrollOrdered(ctx, client, channelID, slice, quotas[index], int64(index) == lastPopulated)
			if scrollErr != nil {
				return ChatWindowResult{Error: true, Message: "Failed to retrieve chat window context", Items: []ChatMessageItem{}}
			}
			points = append(points, slicePoints...)
		}
	}
	items := make([]ChatMessageItem, 0, len(points))
	for _, point := range points {
		parsed := parseChatPoint(point)
		if parsed == nil {
			continue
		}
		if parsed.ChannelID != channelID || parsed.Timestamp < fromUnix || parsed.Timestamp > toUnix {
			continue
		}
		items = append(items, *parsed)
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].Timestamp < items[j].Timestamp
	})
	if int64(len(items)) > limit {
		items = items[:limit]
	}
	return ChatWindowResult{
		Error: false,
		Items: items,
		Total: total,
	}
}
