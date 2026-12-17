package interactions

import (
	"errors"
	"math"
	"slices"
	"unicode/utf8"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

// HypeTrainEventTypes maps original EventSub hype-train types to canonical
// journaled types from live-events-model.ts.
var HypeTrainEventTypes = map[string]string{
	"channel.hype_train.begin":    "channel.hype_train.began",
	"channel.hype_train.progress": "channel.hype_train.updated",
	"channel.hype_train.end":      "channel.hype_train.ended",
}

// AdBreakEventTypes maps original EventSub ad-break types to canonical
// journaled types from live-events-model.ts.
var AdBreakEventTypes = map[string]string{
	"channel.ad_break.begin": "channel.ad_break.began",
}

type HypeUser struct {
	ID    string `json:"id"`
	Login string `json:"login"`
	Name  string `json:"name"`
}

type HypeContribution struct {
	User  HypeUser `json:"user"`
	Type  string   `json:"type"`
	Total int64    `json:"total"`
}

type HypeAllTimeHigh struct {
	Level int64 `json:"level"`
	Total int64 `json:"total"`
}

type HypeTrain struct {
	ID                 string             `json:"id"`
	Phase              string             `json:"phase"`
	Level              int64              `json:"level"`
	Total              int64              `json:"total"`
	Progress           *int64             `json:"progress"`
	Goal               *int64             `json:"goal"`
	TopContributions   []HypeContribution `json:"topContributions"`
	AllTimeHigh        *HypeAllTimeHigh   `json:"allTimeHigh"`
	Type               string             `json:"type"`
	Shared             bool               `json:"shared"`
	SharedParticipants []HypeUser         `json:"sharedParticipants"`
	StartedAt          string             `json:"startedAt"`
	ExpiresAt          *string            `json:"expiresAt"`
	EndedAt            *string            `json:"endedAt"`
	CooldownEndsAt     *string            `json:"cooldownEndsAt"`
}

type HypeTrainCleared struct {
	ID        string `json:"id"`
	StartedAt string `json:"startedAt"`
	At        string `json:"at"`
}

type StoredHypeTrain struct {
	Train      *HypeTrain        `json:"train"`
	OccurredAt string            `json:"occurredAt"`
	Receipts   []string          `json:"receipts"`
	Cleared    *HypeTrainCleared `json:"cleared"`
}

type AdBreak struct {
	StartedAt string `json:"startedAt"`
	Duration  int64  `json:"duration"`
	Automatic bool   `json:"automatic"`
}

type StoredAdBreak struct {
	Ad         AdBreak  `json:"ad"`
	OccurredAt string   `json:"occurredAt"`
	Receipts   []string `json:"receipts"`
}

type AdSchedule struct {
	NextAt           *int64 `json:"nextAt"`
	Duration         *int64 `json:"duration"`
	LastAt           *int64 `json:"lastAt"`
	Snoozes          *int64 `json:"snoozes"`
	SnoozeRefreshAt  *int64 `json:"snoozeRefreshAt"`
	PrerollFreeUntil *int64 `json:"prerollFreeUntil"`
}

const (
	hypeReceiptsLimit = 20
	endedVisibleMs    = int64(2 * 3_600_000)
)

func parseHypeUser(raw any, prefix string) *HypeUser {
	record, ok := recordValue(raw)
	if !ok {
		record = map[string]any{}
	}
	idValue, _ := mapField(record, prefix+"_id")
	loginValue, _ := mapField(record, prefix+"_login")
	nameValue, _ := mapField(record, prefix+"_name")
	id, idOK := idValue.(string)
	login, loginOK := loginValue.(string)
	if !idOK || id == "" || !utf8.ValidString(id) || doc.RuneLen(id) > 64 {
		return nil
	}
	if !loginOK || login == "" || !utf8.ValidString(login) || doc.RuneLen(login) > 64 {
		return nil
	}
	name := login
	if rawName, ok := nameValue.(string); ok && rawName != "" {
		name = doc.LimitRunes(rawName, 64)
	}
	return &HypeUser{ID: id, Login: login, Name: name}
}

// ParseHypeTrain ports parseHypeTrain from live-events-model.ts. It keeps
// only public fields and never retains raw payload fields such as the
// requester identity.
func ParseHypeTrain(eventType string, raw map[string]any, occurredAt string) (*HypeTrain, error) {
	if _, ok := HypeTrainEventTypes[eventType]; !ok {
		return nil, errors.New("Invalid hype train event")
	}
	ended := eventType == "channel.hype_train.end"
	contributions := make([]HypeContribution, 0)
	topRaw := liveList(raw["top_contributions"])
	if len(topRaw) > 10 {
		topRaw = topRaw[:10]
	}
	for _, item := range topRaw {
		record, ok := recordValue(item)
		if !ok {
			record = map[string]any{}
		}
		who := parseHypeUser(record, "user")
		total, err := optionalLiveCount(record["total"])
		if err != nil {
			return nil, err
		}
		if who != nil && total != nil {
			contributionType := "other"
			if kind, ok := record["type"].(string); ok && (kind == "bits" || kind == "subscription") {
				contributionType = kind
			}
			contributions = append(contributions, HypeContribution{
				User:  *who,
				Type:  contributionType,
				Total: *total,
			})
		}
	}
	rawType, rawTypeExists := mapField(raw, "type")
	trainType := "regular"
	switch jsStringValue(rawType, rawTypeExists) {
	case "golden_kappa":
		trainType = "golden_kappa"
	case "treasure":
		trainType = "treasure"
	}
	high, err := optionalLiveCount(raw["all_time_high_level"])
	if err != nil {
		return nil, err
	}
	id, err := validateText(raw["id"], 100, "Invalid live event text")
	if err != nil {
		return nil, err
	}
	levelRaw, err := liveCountValue(raw["level"])
	if err != nil {
		return nil, err
	}
	level := levelRaw
	if level < 1 {
		level = 1
	}
	total, err := liveCountValue(raw["total"])
	if err != nil {
		return nil, err
	}
	var progress *int64
	var goal *int64
	if !ended {
		progress, err = optionalLiveCount(raw["progress"])
		if err != nil {
			return nil, err
		}
		goal, err = optionalLiveCount(raw["goal"])
		if err != nil {
			return nil, err
		}
	}
	var allTimeHigh *HypeAllTimeHigh
	if high != nil {
		highTotal, err := optionalLiveCount(raw["all_time_high_total"])
		if err != nil {
			return nil, err
		}
		value := int64(0)
		if highTotal != nil {
			value = *highTotal
		}
		allTimeHigh = &HypeAllTimeHigh{Level: *high, Total: value}
	}
	shared := flagValue(raw["is_shared_train"])
	sharedParticipants := make([]HypeUser, 0)
	participantsRaw := liveList(raw["shared_train_participants"])
	if len(participantsRaw) > 10 {
		participantsRaw = participantsRaw[:10]
	}
	for _, item := range participantsRaw {
		if participant := parseHypeUser(item, "broadcaster_user"); participant != nil {
			sharedParticipants = append(sharedParticipants, *participant)
		}
	}
	startedAt, err := validateTimestamp(raw["started_at"], 40, "Invalid live event text", "Invalid live event timestamp")
	if err != nil {
		return nil, err
	}
	var expiresAt *string
	if !ended {
		expiresAt, err = optionalLiveTime(raw["expires_at"], "Invalid live event text", "Invalid live event timestamp")
		if err != nil {
			return nil, err
		}
	}
	var endedAt *string
	if ended {
		endedAt, err = optionalLiveTime(raw["ended_at"], "Invalid live event text", "Invalid live event timestamp")
		if err != nil {
			return nil, err
		}
		if endedAt == nil {
			fallback, err := validateTimestamp(occurredAt, 40, "Invalid live event text", "Invalid live event timestamp")
			if err != nil {
				return nil, err
			}
			endedAt = &fallback
		}
	}
	var cooldownEndsAt *string
	if ended {
		cooldownEndsAt, err = optionalLiveTime(raw["cooldown_ends_at"], "Invalid live event text", "Invalid live event timestamp")
		if err != nil {
			return nil, err
		}
	}
	phase := "active"
	if ended {
		phase = "ended"
	}
	return &HypeTrain{
		ID:                 id,
		Phase:              phase,
		Level:              level,
		Total:              total,
		Progress:           progress,
		Goal:               goal,
		TopContributions:   contributions,
		AllTimeHigh:        allTimeHigh,
		Type:               trainType,
		Shared:             shared,
		SharedParticipants: sharedParticipants,
		StartedAt:          startedAt,
		ExpiresAt:          expiresAt,
		EndedAt:            endedAt,
		CooldownEndsAt:     cooldownEndsAt,
	}, nil
}

func liveTimeAfter(left, right string) bool {
	leftMs, leftOK := wire.ParseJSTimeMs(left)
	rightMs, rightOK := wire.ParseJSTimeMs(right)
	if !leftOK || !rightOK {
		return false
	}
	return leftMs > rightMs
}

func liveReceipts(receipt string, current []string) []string {
	size := len(current) + 1
	if size > hypeReceiptsLimit {
		size = hypeReceiptsLimit
	}
	receipts := make([]string, 0, size)
	receipts = append(receipts, receipt)
	for _, existing := range current {
		if len(receipts) >= hypeReceiptsLimit {
			break
		}
		receipts = append(receipts, existing)
	}
	return receipts
}

// ReduceHypeTrain ports reduceHypeTrain: newer trains (later startedAt)
// replace older ones, an end is final for a train, active updates never lower
// totals and cleared watermarks fence stale updates after a Helix "none".
func ReduceHypeTrain(current *StoredHypeTrain, next *HypeTrain, occurredAt, receipt string) *StoredHypeTrain {
	if next == nil {
		return nil
	}
	var old *HypeTrain
	var currentReceipts []string
	var cleared *HypeTrainCleared
	if current != nil {
		if slices.Contains(current.Receipts, receipt) {
			return nil
		}
		old = current.Train
		currentReceipts = current.Receipts
		cleared = current.Cleared
	}
	receipts := liveReceipts(receipt, currentReceipts)
	if cleared != nil && cleared.ID == next.ID && next.Phase == "active" && !liveTimeAfter(occurredAt, cleared.At) {
		return nil
	}
	if cleared != nil && old == nil && cleared.ID != next.ID && !liveTimeAfter(next.StartedAt, cleared.StartedAt) {
		return nil
	}
	if old != nil && old.ID != next.ID {
		if !liveTimeAfter(next.StartedAt, old.StartedAt) {
			return nil
		}
		return &StoredHypeTrain{Train: next, OccurredAt: occurredAt, Receipts: receipts, Cleared: nil}
	}
	if old != nil && old.ID == next.ID {
		if old.Phase == "ended" && next.Phase == "active" {
			return nil
		}
		if old.Phase == "active" && next.Phase == "active" &&
			(next.Total < old.Total || (next.Total == old.Total && !liveTimeAfter(occurredAt, current.OccurredAt))) {
			return nil
		}
		if old.Phase == "ended" && next.Phase == "ended" {
			return nil
		}
		merged := *next
		if old.Level > merged.Level {
			merged.Level = old.Level
		}
		if merged.AllTimeHigh == nil {
			merged.AllTimeHigh = old.AllTimeHigh
		}
		if merged.Phase == "ended" && old.Total > merged.Total {
			merged.Total = old.Total
		}
		next = &merged
	}
	return &StoredHypeTrain{Train: next, OccurredAt: occurredAt, Receipts: receipts, Cleared: nil}
}

// ClearHypeTrain ports clearHypeTrain: Helix confirmed no train is running.
func ClearHypeTrain(current *StoredHypeTrain, at string) *StoredHypeTrain {
	if current == nil || current.Train == nil || current.Train.Phase != "active" {
		return nil
	}
	receipts := append([]string(nil), current.Receipts...)
	if receipts == nil {
		receipts = []string{}
	}
	return &StoredHypeTrain{
		Train:      nil,
		OccurredAt: current.OccurredAt,
		Receipts:   receipts,
		Cleared: &HypeTrainCleared{
			ID:        current.Train.ID,
			StartedAt: current.Train.StartedAt,
			At:        at,
		},
	}
}

func jsParseMsValue(value string) float64 {
	if ms, ok := wire.ParseJSTimeMs(value); ok {
		return float64(ms)
	}
	return math.NaN()
}

func nullableMsValue(value *string) any {
	if value == nil {
		return nil
	}
	ms := jsParseMsValue(*value)
	if math.IsNaN(ms) {
		return nil
	}
	return int64(ms)
}

func nullableInt64Value(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

// PublicHypeTrain mirrors publicHypeTrain: public fields only, ended trains
// visible until cooldown (at most two hours), millisecond timestamps.
func PublicHypeTrain(stored *StoredHypeTrain, now int64) map[string]any {
	if stored == nil || stored.Train == nil {
		return nil
	}
	train := stored.Train
	if train.Phase == "ended" {
		endedMs := jsParseMsValue(derefString(train.EndedAt))
		cooldownMs := endedMs
		if train.CooldownEndsAt != nil {
			cooldownMs = jsParseMsValue(*train.CooldownEndsAt)
		}
		limit := math.Max(cooldownMs, endedMs)
		limit = math.Min(limit, endedMs+float64(endedVisibleMs))
		if float64(now) >= limit {
			return nil
		}
	}
	return map[string]any{
		"id":                 train.ID,
		"phase":              train.Phase,
		"level":              train.Level,
		"total":              train.Total,
		"progress":           nullableInt64Value(train.Progress),
		"goal":               nullableInt64Value(train.Goal),
		"topContributions":   train.TopContributions,
		"allTimeHigh":        train.AllTimeHigh,
		"type":               train.Type,
		"shared":             train.Shared,
		"sharedParticipants": train.SharedParticipants,
		"startedAt":          nullableMsValue(&train.StartedAt),
		"expiresAt":          nullableMsValue(train.ExpiresAt),
		"endedAt":            nullableMsValue(train.EndedAt),
		"cooldownEndsAt":     nullableMsValue(train.CooldownEndsAt),
	}
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// HypeTrainOverdue reports an active train past its end time with no end
// notification (the caller coalesces recovery).
func HypeTrainOverdue(stored *StoredHypeTrain, now int64) bool {
	if stored == nil || stored.Train == nil || stored.Train.Phase != "active" || stored.Train.ExpiresAt == nil {
		return false
	}
	expiresMs, ok := wire.ParseJSTimeMs(*stored.Train.ExpiresAt)
	if !ok {
		return false
	}
	return expiresMs+10_000 < now
}

// ParseAdBreak ports parseAdBreak; requester identities are never retained.
func ParseAdBreak(raw map[string]any) (AdBreak, error) {
	startedAt, err := validateTimestamp(raw["started_at"], 40, "Invalid live event text", "Invalid live event timestamp")
	if err != nil {
		return AdBreak{}, err
	}
	duration, err := liveCountValue(raw["duration_seconds"])
	if err != nil {
		return AdBreak{}, err
	}
	if duration > 600 {
		duration = 600
	}
	return AdBreak{StartedAt: startedAt, Duration: duration, Automatic: flagValue(raw["is_automatic"])}, nil
}

// ReduceAdBreak ports reduceAdBreak: a later break replaces an earlier one; a
// delayed older notification never does.
func ReduceAdBreak(current *StoredAdBreak, next AdBreak, occurredAt, receipt string) *StoredAdBreak {
	var currentReceipts []string
	if current != nil {
		if slices.Contains(current.Receipts, receipt) {
			return nil
		}
		currentReceipts = current.Receipts
		if !liveTimeAfter(next.StartedAt, current.Ad.StartedAt) {
			return nil
		}
	}
	return &StoredAdBreak{
		Ad:         next,
		OccurredAt: occurredAt,
		Receipts:   liveReceipts(receipt, currentReceipts),
	}
}

// ParseAdSchedule ports parseAdSchedule; nil raw is the baseline undefined.
func ParseAdSchedule(raw map[string]any, fetchedAt int64) (*AdSchedule, error) {
	if raw == nil {
		return nil, nil
	}
	preroll, err := optionalLiveCount(raw["preroll_free_time"])
	if err != nil {
		return nil, err
	}
	at := func(key string) (*int64, error) {
		text, err := optionalLiveTime(raw[key], "Invalid live event text", "Invalid live event timestamp")
		if err != nil {
			return nil, err
		}
		if text == nil {
			return nil, nil
		}
		ms, ok := wire.ParseJSTimeMs(*text)
		if !ok {
			return nil, errors.New("Invalid live event timestamp")
		}
		return &ms, nil
	}
	nextAt, err := at("next_ad_at")
	if err != nil {
		return nil, err
	}
	duration, err := optionalLiveCount(raw["duration"])
	if err != nil {
		return nil, err
	}
	lastAt, err := at("last_ad_at")
	if err != nil {
		return nil, err
	}
	snoozes, err := optionalLiveCount(raw["snooze_count"])
	if err != nil {
		return nil, err
	}
	snoozeRefreshAt, err := at("snooze_refresh_at")
	if err != nil {
		return nil, err
	}
	var prerollFreeUntil *int64
	if preroll != nil && *preroll != 0 {
		value := fetchedAt + *preroll*1000
		prerollFreeUntil = &value
	}
	return &AdSchedule{
		NextAt:           nextAt,
		Duration:         duration,
		LastAt:           lastAt,
		Snoozes:          snoozes,
		SnoozeRefreshAt:  snoozeRefreshAt,
		PrerollFreeUntil: prerollFreeUntil,
	}, nil
}

func adScheduleView(schedule *AdSchedule) any {
	if schedule == nil {
		return nil
	}
	return map[string]any{
		"nextAt":           nullableInt64Value(schedule.NextAt),
		"duration":         nullableInt64Value(schedule.Duration),
		"lastAt":           nullableInt64Value(schedule.LastAt),
		"snoozes":          nullableInt64Value(schedule.Snoozes),
		"snoozeRefreshAt":  nullableInt64Value(schedule.SnoozeRefreshAt),
		"prerollFreeUntil": nullableInt64Value(schedule.PrerollFreeUntil),
	}
}

// PublicAds mirrors publicAds: running break computed against now plus the
// known schedule.
func PublicAds(stored *StoredAdBreak, schedule *AdSchedule, now int64) map[string]any {
	var active any
	if stored != nil {
		ad := stored.Ad
		if startedMs, ok := wire.ParseJSTimeMs(ad.StartedAt); ok {
			endsAt := startedMs + ad.Duration*1000
			if now < endsAt {
				active = map[string]any{
					"startedAt": startedMs,
					"endsAt":    endsAt,
					"duration":  ad.Duration,
					"automatic": ad.Automatic,
				}
			}
		}
	}
	return map[string]any{"active": active, "schedule": adScheduleView(schedule)}
}
