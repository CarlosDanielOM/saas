package functions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
	"dimacron/internal/eventsub"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

const (
	twitchSnapshotTTLSeconds       = 3600
	twitchUnfedTTLSeconds          = 5
	twitchOverdueGraceMS           = 10000
	twitchCanceledTTLSeconds       = 7 * 86400
	twitchInvalidatedTTLSeconds    = 300
	twitchFeedTTLSeconds           = 600
	twitchEnsureTTLSeconds         = 3600
	twitchInteractionCallback      = "https://subscriptions.domdimabot.com/eventsub"
	twitchInteractionReadJoinLimit = 10000
)

type twitchInteractionOption struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Value int64  `json:"value"`
	Users int64  `json:"users"`
}

type twitchInteractionSnapshot struct {
	Kind      string                    `json:"kind"`
	ID        string                    `json:"id"`
	Title     string                    `json:"title"`
	Status    string                    `json:"status"`
	Options   []twitchInteractionOption `json:"options"`
	WinnerID  *string                   `json:"winnerId"`
	StartedAt float64                   `json:"startedAt"`
	EndsAt    *float64                  `json:"endsAt"`
	At        float64                   `json:"at"`
}

type twitchInteractionState struct {
	Kind      string
	ID        string
	Title     string
	Phase     string
	Choices   []twitchInteractionChoice
	StartedAt string
	Deadline  *string
	EndedAt   *string
	WinnerID  *string
}

type twitchInteractionChoice struct {
	ID     string
	Title  string
	Votes  int64
	Points int64
	Users  int64
}

type twitchStoredInteraction struct {
	Generation string
	Snapshot   *twitchInteractionSnapshot
}

type twitchInteractionCache struct {
	client redis.UniversalClient
}

type twitchStoredRaw struct {
	JSON       string
	Generation string
}

const twitchStoreSnapshotScript = `
local cur = redis.call('HMGET', KEYS[1], 'id', 'started', 'rank', 'total', 'at', 'generation')
if ARGV[1] == 'seen' then
  if (cur[6] or '') ~= ARGV[2] then return 0 end
elseif cur[1] and cur[1] ~= '' then
  if ARGV[3] == '' then return 0 end
  if cur[1] ~= ARGV[3] then
    if tonumber(ARGV[4]) < tonumber(cur[2]) then return 0 end
  else
    local rank, total, crank, ctotal = tonumber(ARGV[5]), tonumber(ARGV[6]), tonumber(cur[3]), tonumber(cur[4])
    if rank < crank then return 0 end
    if rank == crank and (total < ctotal or (total == ctotal and tonumber(ARGV[7]) < tonumber(cur[5]))) then return 0 end
  end
end
redis.call('HSET', KEYS[1], 'id', ARGV[3], 'started', ARGV[4], 'rank', ARGV[5], 'total', ARGV[6], 'at', ARGV[7], 'generation', ARGV[8], 'json', ARGV[9])
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[10]))
return 1`

const twitchInvalidateSnapshotScript = `
redis.call('DEL', KEYS[1])
redis.call('HSET', KEYS[1], 'generation', ARGV[1])
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[2]))
return 1`

func twitchSnapshotKey(channel, kind string) string {
	return "twitch:" + channel + ":" + kind + ":snapshot"
}

func twitchCanceledKey(channel, pollID string) string {
	return "twitch:" + channel + ":poll:canceled:" + pollID
}

func twitchFeedKey(channel, kind string) string {
	return "twitch:" + channel + ":" + kind + ":feed"
}

func twitchEnsureKey(channel, kind string) string {
	return "twitch:" + channel + ":" + kind + ":feed:ensure"
}

func twitchInteractionSubscriptions(kind string) []string {
	if kind == "poll" {
		return []string{"channel.poll.begin", "channel.poll.progress", "channel.poll.end"}
	}
	return []string{"channel.prediction.begin", "channel.prediction.progress", "channel.prediction.lock", "channel.prediction.end"}
}

func twitchInteractionRank(status string) float64 {
	if status == "ended" || status == "canceled" {
		return 2
	}
	if status == "locked" {
		return 1
	}
	if status == "active" {
		return 0
	}
	return -1
}

func twitchInteractionTotal(snapshot *twitchInteractionSnapshot) int64 {
	if snapshot == nil {
		return 0
	}
	var total int64
	for _, option := range snapshot.Options {
		total += option.Value
	}
	return total
}

func twitchInteractionReal(snapshot *twitchInteractionSnapshot) bool {
	return snapshot != nil && snapshot.ID != ""
}

func twitchInteractionOverdue(snapshot *twitchInteractionSnapshot, now float64) bool {
	return snapshot != nil && snapshot.Status == "active" && snapshot.EndsAt != nil && now > *snapshot.EndsAt+twitchOverdueGraceMS
}

func twitchInteractionTTLSeconds(snapshot *twitchInteractionSnapshot, fed bool, now float64) int64 {
	if twitchInteractionReal(snapshot) && fed && !twitchInteractionOverdue(snapshot, now) {
		return twitchSnapshotTTLSeconds
	}
	return twitchUnfedTTLSeconds
}

func twitchInteractionUsable(snapshot *twitchInteractionSnapshot, fed bool, now float64) bool {
	if snapshot == nil {
		return false
	}
	if now-snapshot.At < twitchUnfedTTLSeconds*1000 {
		return true
	}
	return twitchInteractionReal(snapshot) && fed && !twitchInteractionOverdue(snapshot, now)
}

func twitchEmptyInteraction(kind, status string, now float64) twitchInteractionSnapshot {
	return twitchInteractionSnapshot{
		Kind:    kind,
		Status:  status,
		Options: []twitchInteractionOption{},
		At:      now,
	}
}

func twitchInteractionTime(value any) (string, bool) {
	text, ok := value.(string)
	if !ok {
		return "", false
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || utf8.RuneCountInString(text) > 40 {
		return "", false
	}
	if len(text) < 11 || text[4] != '-' || text[7] != '-' || text[10] != 'T' {
		return "", false
	}
	for i := 0; i < 10; i++ {
		if i == 4 || i == 7 {
			continue
		}
		if text[i] < '0' || text[i] > '9' {
			return "", false
		}
	}
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999999Z0700",
		"2006-01-02T15:04:05Z0700",
	}
	for _, layout := range layouts {
		if _, err := time.Parse(layout, text); err == nil {
			return text, true
		}
	}
	return "", false
}

func twitchInteractionTimeMillis(value any) (float64, bool) {
	text, ok := value.(string)
	if !ok {
		return 0, false
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || utf8.RuneCountInString(text) > 40 {
		return 0, false
	}
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999999Z0700",
		"2006-01-02T15:04:05Z0700",
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, text); err == nil {
			return float64(parsed.UnixMilli()), true
		}
	}
	return 0, false
}

func twitchInteractionText(value any, maxRunes int) (string, bool) {
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > maxRunes {
		return "", false
	}
	return text, true
}

func twitchInteractionCount(value any) (int64, bool) {
	switch typed := value.(type) {
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || math.Trunc(typed) != typed || typed < 0 || typed > 9007199254740991 {
			return 0, false
		}
		return int64(typed), true
	case float32:
		return twitchIntegerCount(float64(typed))
	case int:
		if typed < 0 {
			return 0, false
		}
		return int64(typed), true
	case int8:
		if typed < 0 {
			return 0, false
		}
		return int64(typed), true
	case int16:
		if typed < 0 {
			return 0, false
		}
		return int64(typed), true
	case int32:
		if typed < 0 {
			return 0, false
		}
		return int64(typed), true
	case int64:
		if typed < 0 || typed > 9007199254740991 {
			return 0, false
		}
		return typed, true
	case uint:
		if uint64(typed) > 9007199254740991 {
			return 0, false
		}
		return int64(typed), true
	case uint8:
		return int64(typed), true
	case uint16:
		return int64(typed), true
	case uint32:
		return int64(typed), true
	case uint64:
		if typed > 9007199254740991 {
			return 0, false
		}
		return int64(typed), true
	default:
		return 0, false
	}
}

func twitchPositiveCountOrZero(value any) int64 {
	count, ok := twitchInteractionCount(value)
	if !ok || count <= 0 {
		return 0
	}
	return count
}

func twitchParseInteraction(typeName string, event map[string]any, occurredAt, receipt string) (twitchInteractionState, error) {
	kind := ""
	if typeName == "channel.poll.begin" || typeName == "channel.poll.progress" || typeName == "channel.poll.end" {
		kind = "poll"
	} else if typeName == "channel.prediction.begin" || typeName == "channel.prediction.progress" || typeName == "channel.prediction.lock" || typeName == "channel.prediction.end" {
		kind = "prediction"
	} else {
		return twitchInteractionState{}, errors.New("Invalid interaction event")
	}
	ending := strings.HasSuffix(typeName, ".end")
	beginning := strings.HasSuffix(typeName, ".begin")
	phase := "active"
	if ending {
		status, ok := event["status"].(string)
		if !ok {
			return twitchInteractionState{}, errors.New("Invalid interaction status")
		}
		if kind == "poll" {
			if status != "completed" && status != "terminated" && status != "archived" {
				return twitchInteractionState{}, errors.New("Invalid interaction status")
			}
		} else if status != "resolved" && status != "canceled" {
			return twitchInteractionState{}, errors.New("Invalid interaction status")
		}
		phase = status
	} else if strings.HasSuffix(typeName, ".lock") {
		phase = "locked"
	}
	rawKey := "outcomes"
	if kind == "poll" {
		rawKey = "choices"
	}
	raw := twitchArrayField(event, rawKey)
	if len(raw) < 2 || len(raw) > map[bool]int{true: 5, false: 10}[kind == "poll"] {
		return twitchInteractionState{}, errors.New("Invalid interaction choices")
	}
	choices := make([]twitchInteractionChoice, 0, len(raw))
	seenIDs := make(map[string]struct{})
	for _, item := range raw {
		choiceMap, ok := item.(map[string]any)
		if !ok || choiceMap == nil {
			return twitchInteractionState{}, errors.New("Invalid interaction choice")
		}
		id, ok := twitchInteractionText(choiceMap["id"], 100)
		if !ok {
			return twitchInteractionState{}, errors.New("Invalid interaction text")
		}
		title, ok := twitchInteractionText(choiceMap["title"], 200)
		if !ok {
			return twitchInteractionState{}, errors.New("Invalid interaction text")
		}
		if _, duplicate := seenIDs[id]; duplicate {
			return twitchInteractionState{}, errors.New("Duplicate interaction choices")
		}
		seenIDs[id] = struct{}{}
		choice := twitchInteractionChoice{ID: id, Title: title}
		if kind == "poll" {
			votesRaw, exists := choiceMap["votes"]
			if !exists || votesRaw == nil {
				if beginning {
					votesRaw = float64(0)
				} else {
					return twitchInteractionState{}, errors.New("Invalid interaction count")
				}
			}
			votes, ok := twitchInteractionCount(votesRaw)
			if !ok {
				return twitchInteractionState{}, errors.New("Invalid interaction count")
			}
			channelPointsRaw, exists := choiceMap["channel_points_votes"]
			if !exists || channelPointsRaw == nil {
				channelPointsRaw = float64(0)
			}
			channelPoints, ok := twitchInteractionCount(channelPointsRaw)
			if !ok {
				return twitchInteractionState{}, errors.New("Invalid interaction count")
			}
			if channelPoints > votes {
				return twitchInteractionState{}, errors.New("Channel Points votes exceed total votes")
			}
			choice.Votes = votes
		} else {
			usersRaw, exists := choiceMap["users"]
			if !exists || usersRaw == nil {
				if beginning {
					usersRaw = float64(0)
				} else {
					return twitchInteractionState{}, errors.New("Invalid interaction count")
				}
			}
			users, ok := twitchInteractionCount(usersRaw)
			if !ok {
				return twitchInteractionState{}, errors.New("Invalid interaction count")
			}
			pointsRaw, exists := choiceMap["channel_points"]
			if !exists || pointsRaw == nil {
				if beginning {
					pointsRaw = float64(0)
				} else {
					return twitchInteractionState{}, errors.New("Invalid interaction count")
				}
			}
			points, ok := twitchInteractionCount(pointsRaw)
			if !ok {
				return twitchInteractionState{}, errors.New("Invalid interaction count")
			}
			choice.Users = users
			choice.Points = points
		}
		choices = append(choices, choice)
	}
	var winnerID *string
	if kind == "prediction" && phase == "resolved" {
		winner, ok := twitchInteractionText(event["winning_outcome_id"], 100)
		if !ok {
			return twitchInteractionState{}, errors.New("Invalid interaction text")
		}
		found := false
		for _, choice := range choices {
			if choice.ID == winner {
				found = true
				break
			}
		}
		if !found {
			return twitchInteractionState{}, errors.New("Invalid winning outcome")
		}
		winnerID = &winner
	}
	if phase == "locked" {
		if _, ok := twitchInteractionTime(event["locked_at"]); !ok {
			return twitchInteractionState{}, errors.New("Invalid interaction timestamp")
		}
	}
	startedAt, ok := twitchInteractionTime(event["started_at"])
	if !ok {
		return twitchInteractionState{}, errors.New("Invalid interaction timestamp")
	}
	terminal := phase != "active" && phase != "locked"
	var deadline *string
	if !terminal && phase != "locked" {
		deadlineKey := "locks_at"
		if kind == "poll" {
			deadlineKey = "ends_at"
		}
		deadlineValue, ok := twitchInteractionTime(event[deadlineKey])
		if !ok {
			return twitchInteractionState{}, errors.New("Invalid interaction timestamp")
		}
		deadline = &deadlineValue
	}
	var endedAt *string
	if ending {
		endedValue, ok := twitchInteractionTime(event["ended_at"])
		if !ok {
			return twitchInteractionState{}, errors.New("Invalid interaction timestamp")
		}
		endedAt = &endedValue
	}
	id, ok := twitchInteractionText(event["id"], 100)
	if !ok {
		return twitchInteractionState{}, errors.New("Invalid interaction text")
	}
	title, ok := twitchInteractionText(event["title"], 200)
	if !ok {
		return twitchInteractionState{}, errors.New("Invalid interaction text")
	}
	if _, ok := twitchInteractionTime(occurredAt); !ok {
		return twitchInteractionState{}, errors.New("Invalid interaction timestamp")
	}
	if _, ok := twitchInteractionText(receipt, 200); !ok {
		return twitchInteractionState{}, errors.New("Invalid interaction text")
	}
	return twitchInteractionState{
		Kind:      kind,
		ID:        id,
		Title:     title,
		Phase:     phase,
		Choices:   choices,
		StartedAt: startedAt,
		Deadline:  deadline,
		EndedAt:   endedAt,
		WinnerID:  winnerID,
	}, nil
}

func twitchEventSnapshot(typeName string, event map[string]any, now float64) *twitchInteractionSnapshot {
	if event == nil {
		return nil
	}
	occurredAt := time.UnixMilli(int64(now)).UTC().Format("2006-01-02T15:04:05.000Z")
	state, err := twitchParseInteraction(typeName, event, occurredAt, "snapshot")
	if err != nil {
		return nil
	}
	status := "ended"
	switch state.Phase {
	case "active":
		status = "active"
	case "locked":
		status = "locked"
	case "canceled":
		status = "canceled"
	}
	startedAt, _ := twitchInteractionTimeMillis(state.StartedAt)
	snapshot := &twitchInteractionSnapshot{
		Kind:      state.Kind,
		ID:        state.ID,
		Title:     state.Title,
		Status:    status,
		WinnerID:  state.WinnerID,
		StartedAt: startedAt,
		At:        now,
		Options:   make([]twitchInteractionOption, 0, len(state.Choices)),
	}
	if status == "active" && state.Deadline != nil {
		if endsAt, ok := twitchInteractionTimeMillis(*state.Deadline); ok {
			snapshot.EndsAt = &endsAt
		}
	}
	for _, choice := range state.Choices {
		value := choice.Points
		if state.Kind == "poll" {
			value = choice.Votes
		}
		snapshot.Options = append(snapshot.Options, twitchInteractionOption{
			ID:    choice.ID,
			Title: choice.Title,
			Value: value,
			Users: choice.Users,
		})
	}
	return snapshot
}

func twitchPayloadSnapshot(kind string, payload map[string]any, now float64) *twitchInteractionSnapshot {
	if payload == nil {
		return nil
	}
	rawKey := "outcomes"
	if kind == "poll" {
		rawKey = "choices"
	}
	if twitchArrayField(payload, rawKey) == nil {
		return nil
	}
	phases := make([]string, 0, 4)
	if _, ok := payload["status"].(string); ok {
		phases = append(phases, "end")
	}
	if kind == "prediction" && Truthy(payload["locked_at"]) {
		phases = append(phases, "lock")
	}
	phases = append(phases, "progress", "begin")
	for _, phase := range phases {
		if snapshot := twitchEventSnapshot("channel."+kind+"."+phase, payload, now); snapshot != nil {
			return snapshot
		}
	}
	return nil
}

func twitchPollStatus(raw any) string {
	status := strings.ToUpper(ValueString(raw))
	if status == "ACTIVE" {
		return "active"
	}
	if status == "COMPLETED" || status == "TERMINATED" || status == "ARCHIVED" {
		return "ended"
	}
	return "canceled"
}

func twitchPredictionStatus(raw any) string {
	status := strings.ToUpper(ValueString(raw))
	if status == "ACTIVE" {
		return "active"
	}
	if status == "LOCKED" {
		return "locked"
	}
	if status == "RESOLVED" {
		return "ended"
	}
	return "canceled"
}

func twitchDeadline(start float64, seconds any) *float64 {
	length, ok := twitchNumber(seconds)
	if start <= 0 || !ok || math.IsNaN(length) || math.IsInf(length, 0) || length <= 0 {
		return nil
	}
	value := start + length*1000
	return &value
}

func twitchPollSnapshot(data map[string]any, now float64) *twitchInteractionSnapshot {
	if data == nil {
		return nil
	}
	id, ok := data["id"].(string)
	if !ok || id == "" {
		return nil
	}
	rawChoices := twitchArrayField(data, "choices")
	if rawChoices == nil {
		return nil
	}
	status := twitchPollStatus(data["status"])
	startedAt := 0.0
	if parsed, ok := twitchInteractionTimeMillis(data["startedAt"]); ok {
		startedAt = parsed
	}
	options := make([]twitchInteractionOption, 0, len(rawChoices))
	for _, item := range rawChoices {
		choice, _ := item.(map[string]any)
		if choice == nil {
			choice = map[string]any{}
		}
		options = append(options, twitchInteractionOption{
			ID:    ValueString(choice["id"]),
			Title: ValueString(choice["title"]),
			Value: twitchPositiveCountOrZero(choice["votes"]),
			Users: 0,
		})
	}
	snapshot := &twitchInteractionSnapshot{
		Kind:      "poll",
		ID:        id,
		Title:     ValueString(data["title"]),
		Status:    status,
		Options:   options,
		WinnerID:  nil,
		StartedAt: startedAt,
		At:        now,
	}
	if status == "active" {
		snapshot.EndsAt = twitchDeadline(startedAt, data["duration"])
	}
	return snapshot
}

func twitchPredictionSnapshot(data map[string]any, now float64) *twitchInteractionSnapshot {
	if data == nil {
		return nil
	}
	id, ok := data["id"].(string)
	if !ok || id == "" {
		return nil
	}
	rawOutcomes := twitchArrayField(data, "outcomes")
	if rawOutcomes == nil {
		return nil
	}
	statusRaw := data["status"]
	if statusRaw == nil {
		statusRaw = data["predictionStatus"]
	}
	status := twitchPredictionStatus(statusRaw)
	startedAt := 0.0
	if parsed, ok := twitchInteractionTimeMillis(data["createdAt"]); ok {
		startedAt = parsed
	}
	options := make([]twitchInteractionOption, 0, len(rawOutcomes))
	for _, item := range rawOutcomes {
		outcome, _ := item.(map[string]any)
		if outcome == nil {
			outcome = map[string]any{}
		}
		options = append(options, twitchInteractionOption{
			ID:    ValueString(outcome["id"]),
			Title: ValueString(outcome["title"]),
			Value: twitchPositiveCountOrZero(outcome["channel_points"]),
			Users: twitchPositiveCountOrZero(outcome["users"]),
		})
	}
	var winnerID *string
	if status == "ended" {
		if winning, ok := data["winning_outcome_id"].(string); ok {
			for _, option := range options {
				if option.ID == winning {
					copy := winning
					winnerID = &copy
					break
				}
			}
		}
	}
	snapshot := &twitchInteractionSnapshot{
		Kind:      "prediction",
		ID:        id,
		Title:     ValueString(data["title"]),
		Status:    status,
		Options:   options,
		WinnerID:  winnerID,
		StartedAt: startedAt,
		At:        now,
	}
	if status == "active" {
		snapshot.EndsAt = twitchDeadline(startedAt, data["predictionWindow"])
	}
	return snapshot
}

func (c *twitchInteractionCache) get(ctx context.Context, key string) (string, error) {
	if c == nil || c.client == nil {
		return "", errors.New("cache unavailable")
	}
	value, err := c.client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return value, err
}

func (c *twitchInteractionCache) setSeconds(ctx context.Context, key, value string, seconds int64) error {
	if c == nil || c.client == nil {
		return errors.New("cache unavailable")
	}
	return c.client.Set(ctx, key, value, time.Duration(seconds)*time.Second).Err()
}

func (c *twitchInteractionCache) del(ctx context.Context, key string) error {
	if c == nil || c.client == nil {
		return errors.New("cache unavailable")
	}
	return c.client.Del(ctx, key).Err()
}

func twitchRedisString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case []byte:
		return string(typed)
	default:
		return fmt.Sprint(typed)
	}
}

func (c *twitchInteractionCache) read(ctx context.Context, key string) (*twitchStoredRaw, error) {
	if c == nil || c.client == nil {
		return nil, errors.New("cache unavailable")
	}
	values, err := c.client.HMGet(ctx, key, "json", "generation").Result()
	if err != nil {
		return nil, err
	}
	jsonValue := ""
	generation := ""
	if len(values) > 0 {
		jsonValue = twitchRedisString(values[0])
	}
	if len(values) > 1 {
		generation = twitchRedisString(values[1])
	}
	if jsonValue == "" && generation == "" {
		return nil, nil
	}
	return &twitchStoredRaw{JSON: jsonValue, Generation: generation}, nil
}

func (c *twitchInteractionCache) invalidate(ctx context.Context, key string, ttlSeconds int64) error {
	if c == nil || c.client == nil {
		return errors.New("cache unavailable")
	}
	return c.client.Eval(ctx, twitchInvalidateSnapshotScript, []string{key}, twitchRandomUUID(), strconv.FormatInt(ttlSeconds, 10)).Err()
}

func twitchRedisInt(value any) (int64, bool) {
	switch typed := value.(type) {
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	case uint64:
		return int64(typed), true
	case string:
		parsed, err := strconv.ParseInt(typed, 10, 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	case []byte:
		parsed, err := strconv.ParseInt(string(typed), 10, 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	default:
		parsed, ok := twitchNumber(typed)
		if !ok {
			return 0, false
		}
		return int64(parsed), true
	}
}

func (c *twitchInteractionCache) store(ctx context.Context, key string, snapshot *twitchInteractionSnapshot, ttlSeconds int64, seen *string) (bool, error) {
	if c == nil || c.client == nil {
		return false, errors.New("cache unavailable")
	}
	encoded, err := twitchEncodeJSONNoEscape(snapshot)
	if err != nil {
		return false, err
	}
	rule := "event"
	seenValue := ""
	if seen != nil {
		rule = "seen"
		seenValue = *seen
	}
	args := []any{
		rule,
		seenValue,
		snapshot.ID,
		ValueString(snapshot.StartedAt),
		ValueString(twitchInteractionRank(snapshot.Status)),
		ValueString(twitchInteractionTotal(snapshot)),
		ValueString(snapshot.At),
		twitchRandomUUID(),
		string(encoded),
		strconv.FormatInt(ttlSeconds, 10),
	}
	result, err := c.client.Eval(ctx, twitchStoreSnapshotScript, []string{key}, args...).Result()
	if err != nil {
		return false, err
	}
	value, ok := twitchRedisInt(result)
	return ok && value == 1, nil
}

func twitchParseStored(raw *twitchStoredRaw, kind string) *twitchStoredInteraction {
	if raw == nil {
		return nil
	}
	invalidated := &twitchStoredInteraction{Generation: raw.Generation, Snapshot: nil}
	if raw.JSON == "" {
		return invalidated
	}
	var generic map[string]any
	if err := json.Unmarshal([]byte(raw.JSON), &generic); err != nil || generic == nil {
		return invalidated
	}
	if value, ok := generic["kind"].(string); !ok || value != kind {
		return invalidated
	}
	if _, ok := generic["status"].(string); !ok {
		return invalidated
	}
	if _, ok := generic["options"].([]any); !ok {
		return invalidated
	}
	if _, ok := generic["at"].(float64); !ok {
		return invalidated
	}
	var snapshot twitchInteractionSnapshot
	if err := json.Unmarshal([]byte(raw.JSON), &snapshot); err != nil {
		return invalidated
	}
	if snapshot.Options == nil {
		snapshot.Options = []twitchInteractionOption{}
	}
	if snapshot.WinnerID != nil && *snapshot.WinnerID == "" {
		// Keep the pointer; empty is valid JSON string input.
	}
	if snapshot.StartedAt == 0 {
		snapshot.StartedAt = 0
	}
	return &twitchStoredInteraction{Generation: raw.Generation, Snapshot: &snapshot}
}

func twitchReadStored(ctx context.Context, cache *twitchInteractionCache, channel, kind string) *twitchStoredInteraction {
	if cache == nil {
		return nil
	}
	raw, err := cache.read(ctx, twitchSnapshotKey(channel, kind))
	if err != nil {
		return nil
	}
	return twitchParseStored(raw, kind)
}

func twitchWithCanceled(ctx context.Context, cache *twitchInteractionCache, channel string, snapshot twitchInteractionSnapshot) twitchInteractionSnapshot {
	if cache == nil || snapshot.Kind != "poll" || snapshot.Status != "ended" || snapshot.ID == "" {
		return snapshot
	}
	value, err := cache.get(ctx, twitchCanceledKey(channel, snapshot.ID))
	if err != nil || value == "" {
		return snapshot
	}
	copied := snapshot
	copied.Status = "canceled"
	return copied
}

func twitchInteractionIsFed(ctx context.Context, env *platform.Env, cache *twitchInteractionCache, channel, kind string) bool {
	if cache != nil {
		if known, err := cache.get(ctx, twitchFeedKey(channel, kind)); err == nil {
			if known == "1" {
				return true
			}
			if known == "0" {
				return false
			}
		}
	}
	fed := twitchInteractionSubscribed(ctx, env, channel, kind)
	if cache != nil {
		value := "0"
		if fed {
			value = "1"
		}
		_ = cache.setSeconds(ctx, twitchFeedKey(channel, kind), value, twitchFeedTTLSeconds)
	}
	return fed
}

func twitchEnsureInteractionFed(ctx context.Context, env *platform.Env, cache *twitchInteractionCache, channel, kind string) {
	if cache == nil || env == nil || env.Mongo == nil || env.Twitch == nil || channel == "" {
		return
	}
	acquired, err := cache.client.SetNX(ctx, twitchEnsureKey(channel, kind), "1", time.Duration(twitchEnsureTTLSeconds)*time.Second).Result()
	if err != nil || !acquired {
		return
	}
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	go func() {
		defer func() { _ = recover() }()
		runCtx, cancel := context.WithTimeout(baseCtx, 10*time.Second)
		defer cancel()
		if twitchActivateInteraction(runCtx, env, channel, kind) {
			_ = cache.setSeconds(runCtx, twitchFeedKey(channel, kind), "1", twitchFeedTTLSeconds)
		}
	}()
}

func twitchFetchInteraction(ctx context.Context, env *platform.Env, channel, kind string) twitchAPIResult {
	if kind == "poll" {
		return twitchGetPoll(ctx, env, channel, "")
	}
	return twitchGetPrediction(ctx, env, channel, "")
}

func twitchRefreshInteraction(ctx context.Context, env *platform.Env, cache *twitchInteractionCache, channel, kind string, seen *twitchStoredInteraction) twitchInteractionSnapshot {
	startedAt := float64(twitchNowMillis(env))
	var snapshot twitchInteractionSnapshot
	result := twitchFetchInteraction(ctx, env, channel, kind)
	if result.Err {
		status := "unavailable"
		if result.Type == "not_found" || result.Status == http.StatusNotFound {
			status = "none"
		}
		snapshot = twitchEmptyInteraction(kind, status, startedAt)
	} else {
		var parsed *twitchInteractionSnapshot
		if kind == "poll" {
			parsed = twitchPollSnapshot(result.Data, startedAt)
		} else {
			parsed = twitchPredictionSnapshot(result.Data, startedAt)
		}
		if parsed == nil {
			snapshot = twitchEmptyInteraction(kind, "unavailable", startedAt)
		} else {
			snapshot = *parsed
		}
	}
	snapshot = twitchWithCanceled(ctx, cache, channel, snapshot)
	if cache == nil {
		return snapshot
	}
	fed := false
	if snapshot.Status != "unavailable" {
		fed = twitchInteractionIsFed(ctx, env, cache, channel, kind)
	}
	if !fed && snapshot.Status != "unavailable" {
		twitchEnsureInteractionFed(ctx, env, cache, channel, kind)
	}
	ttl := twitchInteractionTTLSeconds(&snapshot, fed, float64(twitchNowMillis(env)))
	seenGeneration := ""
	if seen != nil {
		seenGeneration = seen.Generation
	}
	stored, err := cache.store(ctx, twitchSnapshotKey(channel, kind), &snapshot, ttl, &seenGeneration)
	if err != nil || stored {
		return snapshot
	}
	if latest := twitchReadStored(ctx, cache, channel, kind); latest != nil && latest.Snapshot != nil {
		return *latest.Snapshot
	}
	return snapshot
}

func twitchReadInteraction(ctx context.Context, env *platform.Env, channel, kind string) twitchInteractionSnapshot {
	now := float64(twitchNowMillis(env))
	if channel == "" {
		return twitchEmptyInteraction(kind, "unavailable", now)
	}
	var cache *twitchInteractionCache
	if env != nil && env.Cache != nil {
		if client, err := twitchCacheClient(ctx, env, "twitch-interactions"); err == nil {
			cache = &twitchInteractionCache{client: client}
		}
	}
	stored := twitchReadStored(ctx, cache, channel, kind)
	if stored != nil && stored.Snapshot != nil {
		fed := false
		if twitchInteractionReal(stored.Snapshot) {
			fed = twitchInteractionIsFed(ctx, env, cache, channel, kind)
		}
		if twitchInteractionReal(stored.Snapshot) && !fed {
			twitchEnsureInteractionFed(ctx, env, cache, channel, kind)
		}
		if twitchInteractionUsable(stored.Snapshot, fed, now) {
			return *stored.Snapshot
		}
	}
	return twitchRefreshInteraction(ctx, env, cache, channel, kind, stored)
}

func twitchForgetInteraction(ctx context.Context, env *platform.Env, channel, kind string) {
	if channel == "" {
		return
	}
	if env == nil || env.Cache == nil {
		return
	}
	client, err := twitchCacheClient(ctx, env, "twitch-interactions")
	if err != nil {
		return
	}
	cache := &twitchInteractionCache{client: client}
	_ = cache.invalidate(ctx, twitchSnapshotKey(channel, kind), twitchInvalidatedTTLSeconds)
}

func twitchMarkPollCanceled(ctx context.Context, env *platform.Env, channel, pollID string) {
	if channel == "" || pollID == "" || env == nil || env.Cache == nil {
		return
	}
	client, err := twitchCacheClient(ctx, env, "twitch-interactions")
	if err != nil {
		return
	}
	cache := &twitchInteractionCache{client: client}
	_ = cache.setSeconds(ctx, twitchCanceledKey(channel, pollID), "1", twitchCanceledTTLSeconds)
}

func twitchUnmarkPollCanceled(ctx context.Context, env *platform.Env, channel, pollID string) {
	if channel == "" || pollID == "" {
		return
	}
	if env != nil && env.Cache != nil {
		if client, err := twitchCacheClient(ctx, env, "twitch-interactions"); err == nil {
			cache := &twitchInteractionCache{client: client}
			_ = cache.del(ctx, twitchCanceledKey(channel, pollID))
		}
	}
	twitchForgetInteraction(ctx, env, channel, "poll")
}

func twitchInteractionDispositionKey(channel, kind, id string) string {
	return channel + ":" + kind + ":" + id
}

func twitchClaimInteraction(ctx context.Context, env *platform.Env, channel, kind, id, disposition string) bool {
	if channel == "" || id == "" {
		return false
	}
	db, err := twitchDatabase(ctx, env, "interaction_dispositions")
	if err != nil {
		return false
	}
	document := bson.M{
		"_id":         twitchInteractionDispositionKey(channel, kind, id),
		"channelID":   channel,
		"kind":        kind,
		"disposition": disposition,
		"at":          twitchNow(env),
	}
	_, err = db.Collection("interaction_dispositions").InsertOne(ctx, document)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return false
		}
		return false
	}
	return true
}

func twitchReleaseInteraction(ctx context.Context, env *platform.Env, channel, kind, id, disposition string) {
	if channel == "" || id == "" {
		return
	}
	db, err := twitchDatabase(ctx, env, "interaction_dispositions")
	if err != nil {
		return
	}
	_, _ = db.Collection("interaction_dispositions").DeleteOne(ctx, bson.M{
		"_id":         twitchInteractionDispositionKey(channel, kind, id),
		"disposition": disposition,
	})
}

func twitchInteractionSubscribed(ctx context.Context, env *platform.Env, channel, kind string) bool {
	db, err := twitchDatabase(ctx, env, "twitch-interactions")
	if err != nil {
		return false
	}
	types := twitchInteractionSubscriptions(kind)
	filter := bson.M{"channelID": channel, "type": bson.M{"$in": types}}
	var values []any
	if err := db.Collection("eventsubs").Distinct(ctx, "type", filter).Decode(&values); err != nil {
		return false
	}
	present := make(map[string]struct{}, len(values))
	for _, value := range values {
		if text, ok := value.(string); ok {
			present[text] = struct{}{}
		}
	}
	for _, typ := range types {
		if _, ok := present[typ]; !ok {
			return false
		}
	}
	return true
}

func twitchRemoteMatches(remote eventsub.RemoteSubscription, channel, typ string, activeOnly bool) bool {
	if remote.Type != typ || remote.Version != "1" {
		return false
	}
	if remote.Condition == nil || doc.String(remote.Condition, "broadcaster_user_id") != channel {
		return false
	}
	if remote.Transport == nil || doc.String(remote.Transport, "method") != "webhook" || doc.String(remote.Transport, "callback") != twitchInteractionCallback {
		return false
	}
	if activeOnly {
		return remote.Status == "enabled" || remote.Status == "webhook_callback_verification_pending"
	}
	return true
}

func twitchGetScopes(ctx context.Context, env *platform.Env, channel string) ([]string, bool) {
	query := url.Values{}
	query.Set("user_id", channel)
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "authorization/users", query, nil)
	if err != nil {
		return nil, false
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil || Truthy(twitchErrorField(payload)) {
		return nil, false
	}
	list := twitchArrayField(payload, "data")
	if list == nil {
		return nil, false
	}
	for _, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if twitchStringField(entry, "user_id") != channel {
			continue
		}
		scopes := make([]string, 0)
		for _, rawScope := range twitchArrayField(entry, "scopes") {
			if text, ok := rawScope.(string); ok {
				scopes = append(scopes, text)
			}
		}
		return scopes, true
	}
	return []string{}, true
}

func twitchUpsertEventsub(ctx context.Context, env *platform.Env, id string, set map[string]any) bool {
	db, err := twitchDatabase(ctx, env, "twitch-interactions")
	if err != nil {
		return false
	}
	updateSet := make(map[string]any, len(set))
	for key, value := range set {
		updateSet[key] = value
	}
	updateSet["id"] = id
	defaults := bson.M{
		"enabled":              true,
		"message":              "",
		"watchStreakEnabled":   true,
		"modiversaryMessage":   "",
		"modiversaryEnabled":   true,
		"endMessage":           "",
		"endEnabled":           false,
		"minViewers":           2,
		"temporalBanMessage":   "",
		"clipEnabled":          false,
		"delay":                0,
		"cheerTiers":           []any{},
		"todayFollows":         false,
		"remote_missing_since": nil,
	}
	_, err = db.Collection("eventsubs").UpdateOne(
		ctx,
		bson.M{"id": id},
		bson.M{"$set": updateSet, "$setOnInsert": defaults},
		options.UpdateOne().SetUpsert(true),
	)
	return err == nil
}

func twitchActivateInteraction(ctx context.Context, env *platform.Env, channel, kind string) bool {
	if kind != "poll" && kind != "prediction" {
		return false
	}
	client := eventsub.NewClient(env, nil)
	list, err := client.GetEventsubs(ctx, channel)
	if err != nil || list.Error != "" || !list.DataValid {
		return false
	}
	remote := append([]eventsub.RemoteSubscription(nil), list.Subscriptions...)
	scopes, ok := twitchGetScopes(ctx, env, channel)
	if !ok {
		return false
	}
	scopeSet := make(map[string]struct{}, len(scopes))
	for _, scope := range scopes {
		scopeSet[scope] = struct{}{}
	}
	readScope := "channel:read:polls"
	manageScope := "channel:manage:polls"
	if kind == "prediction" {
		readScope = "channel:read:predictions"
		manageScope = "channel:manage:predictions"
	}
	_, hasRead := scopeSet[readScope]
	_, hasManage := scopeSet[manageScope]
	if !hasRead && !hasManage {
		return false
	}
	account := twitchGetTwitchAccountByID(ctx, env, channel)
	if account == nil {
		return false
	}
	if account.HasPermissions != "true" {
		return false
	}
	if token, tokenErr := twitchint.New(env).GetAccountTokenByID(ctx, channel, "twitch", ""); tokenErr != nil || token == "" {
		return false
	}
	secret := ""
	if env != nil && env.Vars != nil {
		secret = env.Vars.Get("TWITCH_EVENTSUB_SECRET")
	} else {
		secret = platform.OSVars{}.Get("TWITCH_EVENTSUB_SECRET")
	}
	if secret == "" {
		return false
	}
	for _, typ := range twitchInteractionSubscriptions(kind) {
		existing := (*eventsub.RemoteSubscription)(nil)
		for i := range remote {
			if twitchRemoteMatches(remote[i], channel, typ, true) {
				existing = &remote[i]
				break
			}
		}
		if existing != nil {
			set := make(map[string]any, len(existing.Raw)+2)
			for key, value := range existing.Raw {
				set[key] = value
			}
			set["channelID"] = channel
			set["channel"] = account.Name
			if !twitchUpsertEventsub(ctx, env, existing.ID, set) {
				return false
			}
			continue
		}
		stale := make([]eventsub.RemoteSubscription, 0)
		for _, item := range remote {
			if twitchRemoteMatches(item, channel, typ, false) {
				stale = append(stale, item)
			}
		}
		for _, item := range stale {
			query := url.Values{}
			query.Set("id", item.ID)
			response, removeErr := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodDelete, "eventsub/subscriptions", query, nil)
			if removeErr != nil {
				return false
			}
			if response.Status != http.StatusNoContent && response.Status != http.StatusNotFound {
				return false
			}
			if db, dbErr := twitchDatabase(ctx, env, "twitch-interactions"); dbErr == nil {
				_, _ = db.Collection("eventsubs").DeleteOne(ctx, bson.M{"id": item.ID})
			}
		}
		body := map[string]any{
			"type":      typ,
			"version":   "1",
			"condition": map[string]any{"broadcaster_user_id": channel},
			"transport": map[string]any{
				"method":   "webhook",
				"callback": twitchInteractionCallback,
				"secret":   secret,
			},
		}
		response, subscribeErr := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodPost, "eventsub/subscriptions", nil, body)
		if subscribeErr != nil {
			return false
		}
		if response.Status == http.StatusConflict {
			refreshed, refreshErr := client.GetEventsubs(ctx, channel)
			if refreshErr != nil || refreshed.Error != "" || !refreshed.DataValid {
				return false
			}
			found := false
			for _, item := range refreshed.Subscriptions {
				if twitchRemoteMatches(item, channel, typ, true) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
			remote = append([]eventsub.RemoteSubscription(nil), refreshed.Subscriptions...)
			continue
		}
		payload, decodeErr := twitchDecodeJSONObject(response.Body)
		if decodeErr != nil || response.Status < 200 || response.Status >= 300 || Truthy(twitchErrorField(payload)) {
			return false
		}
		list := twitchArrayField(payload, "data")
		if len(list) == 0 {
			return false
		}
		subscription, ok := list[0].(map[string]any)
		if !ok || subscription == nil {
			return false
		}
		set := map[string]any{
			"id":         subscription["id"],
			"status":     subscription["status"],
			"type":       subscription["type"],
			"version":    subscription["version"],
			"condition":  subscription["condition"],
			"created_at": subscription["created_at"],
			"transport":  subscription["transport"],
			"cost":       subscription["cost"],
			"channel":    account.Name,
			"channelID":  channel,
		}
		if !twitchUpsertEventsub(ctx, env, twitchStringField(subscription, "id"), set) {
			return false
		}
	}
	return true
}
