package goals

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"unicode/utf8"

	"dimacron/internal/wire"
)

// Twitch Creator Goals constants mirror goals/twitch.ts.
type TwitchGoalType string

var TWITCH_GOAL_TYPES = []TwitchGoalType{
	"follow", "subscription", "subscription_count", "new_subscription",
	"new_subscription_count", "new_bit", "new_cheerer",
}

var twitchGoalEventTypes = map[string]bool{
	"channel.goal.begin":    true,
	"channel.goal.progress": true,
	"channel.goal.end":      true,
}

// TwitchGoaLEventTypes preserves the ordered baseline mapping keys.
var TwitchGoalEventTypes = []string{"channel.goal.begin", "channel.goal.progress", "channel.goal.end"}

// PREMIUM_TWITCH_GOAL_TYPES are the Twitch goal types whose actions need Premium.
var PREMIUM_TWITCH_GOAL_TYPES = []TwitchGoalType{"new_bit", "new_cheerer"}

// TwitchGoalTypesFor lists Twitch goal types whose actions a plan may use.
func TwitchGoalTypesFor(plan GoalPlan) []TwitchGoalType {
	out := make([]TwitchGoalType, 0, len(TWITCH_GOAL_TYPES))
	for _, typ := range TWITCH_GOAL_TYPES {
		if plan == GoalPlanFree && IsPremiumTwitchGoalType(typ) {
			continue
		}
		out = append(out, typ)
	}
	return out
}

// IsTwitchGoalType reports whether value is one of TWITCH_GOAL_TYPES (without follower aliasing).
func IsTwitchGoalType(value any) bool {
	text, ok := value.(string)
	if !ok {
		return false
	}
	return slices.Contains(TWITCH_GOAL_TYPES, TwitchGoalType(text))
}

// IsPremiumTwitchGoalType reports whether typ is a Premium-gated Twitch goal type.
func IsPremiumTwitchGoalType(typ TwitchGoalType) bool {
	return typ == "new_bit" || typ == "new_cheerer"
}

// TwitchGoalObservation is one parsed Twitch goal event (begin/progress/end).
type TwitchGoalObservation struct {
	ID          string
	Type        TwitchGoalType
	Description string
	Current     int64
	Target      int64
	StartedAt   string
	Achieved    *bool
	EndedAt     *string
	Kind        string // begin | progress | end (empty for Helix rows)
}

type TwitchGoalStatus string

const (
	TwitchGoalStatusActive  TwitchGoalStatus = "active"
	TwitchGoalStatusReached TwitchGoalStatus = "reached"
	TwitchGoalStatusEnded   TwitchGoalStatus = "ended"
)

type TwitchGoalPhase string

const (
	TwitchGoalPhaseActive  TwitchGoalPhase = "active"
	TwitchGoalPhaseMissing TwitchGoalPhase = "missing"
	TwitchGoalPhaseEnded   TwitchGoalPhase = "ended"
)

// TwitchGoal is one stored Twitch Creator Goal observation state.
type TwitchGoal struct {
	ID           string          `json:"id"`
	Type         TwitchGoalType  `json:"type"`
	Description  string          `json:"description"`
	Current      int64           `json:"current"`
	Target       int64           `json:"target"`
	StartedAt    string          `json:"startedAt"`
	Phase        TwitchGoalPhase `json:"phase"`
	Achieved     *bool           `json:"achieved"`
	EndedAt      *string         `json:"endedAt"`
	EventAt      *string         `json:"eventAt"`
	SeenAt       *string         `json:"seenAt"`
	MissingSince *string         `json:"missingSince"`
	SeenBelow    bool            `json:"seenBelow"`
	AboveSeenAt  *string         `json:"aboveSeenAt"`
	ReachedAt    *string         `json:"reachedAt"`
	ReachedBy    string          `json:"reachedBy"`
}

// StoredTwitchGoals is the overlay_interactions state for channel:twitchgoals.
type StoredTwitchGoals struct {
	Goals     []TwitchGoal `json:"goals"`
	Receipts  []string     `json:"receipts"`
	Access    string       `json:"access"`
	CheckedAt *string      `json:"checkedAt"`
}

// TwitchGoalView is the Goals-page projection of a stored Twitch goal.
type TwitchGoalView struct {
	ID          string           `json:"id"`
	Type        TwitchGoalType   `json:"type"`
	Description string           `json:"description"`
	Current     int64            `json:"current"`
	Target      int64            `json:"target"`
	Percent     float64          `json:"percent"`
	Status      TwitchGoalStatus `json:"status"`
	Achieved    *bool            `json:"achieved"`
	StartedAt   int64            `json:"startedAt"`
	EndedAt     *int64           `json:"endedAt"`
}

// TwitchGoalViewWithOutcome is a Twitch goal view with an optional settled outcome.
type TwitchGoalViewWithOutcome struct {
	TwitchGoalView
	Outcome *GoalOutcome `json:"outcome,omitempty"`
}

// PublicTwitchGoal is the custom-widget Twitch goal shape.
type PublicTwitchGoal struct {
	ID            string           `json:"id"`
	Source        string           `json:"source"`
	TwitchType    TwitchGoalType   `json:"twitchType"`
	Name          string           `json:"name"`
	Metric        string           `json:"metric"`
	Mode          string           `json:"mode"`
	Target        int64            `json:"target"`
	Current       int64            `json:"current"`
	Percent       float64          `json:"percent"`
	Currency      any              `json:"currency"`
	Status        TwitchGoalStatus `json:"status"`
	Achieved      *bool            `json:"achieved"`
	StartsAt      int64            `json:"startsAt"`
	EndsAt        *int64           `json:"endsAt"`
	WindowSeconds any              `json:"windowSeconds"`
	Period        any              `json:"period"`
}

// TwitchGoalMetric maps Twitch goal types to widget metric names.
var TwitchGoalMetric = map[TwitchGoalType]string{
	"follow":                 "follows",
	"subscription":           "subPoints",
	"subscription_count":     "subs",
	"new_subscription":       "subPoints",
	"new_subscription_count": "subs",
	"new_bit":                "bits",
	"new_cheerer":            "cheerers",
}

var twitchGoalTypeNames = map[TwitchGoalType]string{
	"follow":                 "Follower goal",
	"subscription":           "Sub points goal",
	"subscription_count":     "Sub goal",
	"new_subscription":       "New sub points goal",
	"new_subscription_count": "New sub goal",
	"new_bit":                "Bits goal",
	"new_cheerer":            "Cheerer goal",
}

func failTwitch(message string) error {
	return errors.New(message)
}

var (
	twitchGoalIDPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	twitchGoalTimePrefix  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T`)
	twitchCountStringExpr = regexp.MustCompile(`^\d{1,15}$`)
)

func twitchCount(value any) (int64, error) {
	if text, ok := value.(string); ok {
		if !twitchCountStringExpr.MatchString(text) {
			return 0, failTwitch("Invalid Twitch goal amount")
		}
		parsed, err := strconv.ParseInt(text, 10, 64)
		if err != nil || parsed < 0 || parsed > maxSafeInteger {
			return 0, failTwitch("Invalid Twitch goal amount")
		}
		return parsed, nil
	}
	number, ok := safeIntegerValue(value)
	if !ok || number < 0 {
		return 0, failTwitch("Invalid Twitch goal amount")
	}
	return number, nil
}

func twitchTime(value any) (string, error) {
	text, ok := value.(string)
	if !ok || !utf8.ValidString(text) || runeLength(text) > 40 || !twitchGoalTimePrefix.MatchString(text) {
		return "", failTwitch("Invalid Twitch goal time")
	}
	if _, ok := wire.ParseJSTimeMs(text); !ok {
		return "", failTwitch("Invalid Twitch goal time")
	}
	return text, nil
}

// TwitchGoalID validates a Twitch goal id.
func TwitchGoalID(value any) (string, error) {
	text, ok := value.(string)
	if !ok || !twitchGoalIDPattern.MatchString(text) {
		return "", failTwitch("Invalid Twitch goal id")
	}
	return text, nil
}

func parseTwitchGoalType(value any) (TwitchGoalType, error) {
	text, ok := value.(string)
	if !ok {
		return "", failTwitch("Unknown Twitch goal type")
	}
	if text == "follower" {
		text = "follow"
	}
	if slices.Contains(TWITCH_GOAL_TYPES, TwitchGoalType(text)) {
		return TwitchGoalType(text), nil
	}
	return "", failTwitch("Unknown Twitch goal type")
}

func twitchDescription(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	return limitRunes(trimJS(text), 40)
}

// ParseTwitchGoalEvent parses one channel.goal.* EventSub notification.
func ParseTwitchGoalEvent(subscriptionType string, event map[string]any) (TwitchGoalObservation, error) {
	if !twitchGoalEventTypes[subscriptionType] {
		return TwitchGoalObservation{}, failTwitch("Invalid Twitch goal event")
	}
	kind := "progress"
	if subscriptionType == "channel.goal.end" {
		kind = "end"
	} else if subscriptionType == "channel.goal.begin" {
		kind = "begin"
	}
	id, err := TwitchGoalID(event["id"])
	if err != nil {
		return TwitchGoalObservation{}, err
	}
	typ, err := parseTwitchGoalType(event["type"])
	if err != nil {
		return TwitchGoalObservation{}, err
	}
	description := twitchDescription(event["description"])
	current, err := twitchCount(event["current_amount"])
	if err != nil {
		return TwitchGoalObservation{}, err
	}
	target, err := twitchCount(event["target_amount"])
	if err != nil {
		return TwitchGoalObservation{}, err
	}
	if target < 1 {
		target = 1
	}
	startedAt, err := twitchTime(event["started_at"])
	if err != nil {
		return TwitchGoalObservation{}, err
	}
	var achieved *bool
	if kind == "end" {
		value := false
		switch raw := event["is_achieved"].(type) {
		case bool:
			value = raw
		case string:
			value = raw == "true"
		}
		achieved = &value
	}
	var endedAt *string
	if kind == "end" {
		raw, present := event["ended_at"]
		if present && raw != nil {
			if text, ok := raw.(string); !ok || text != "" {
				parsed, err := twitchTime(raw)
				if err != nil {
					return TwitchGoalObservation{}, err
				}
				endedAt = &parsed
			}
		}
	}
	return TwitchGoalObservation{
		ID:          id,
		Type:        typ,
		Description: description,
		Current:     current,
		Target:      target,
		StartedAt:   startedAt,
		Achieved:    achieved,
		EndedAt:     endedAt,
		Kind:        kind,
	}, nil
}

// ParseHelixGoal parses one Helix GET /goals row.
func ParseHelixGoal(row map[string]any) (TwitchGoalObservation, error) {
	id, err := TwitchGoalID(row["id"])
	if err != nil {
		return TwitchGoalObservation{}, err
	}
	typ, err := parseTwitchGoalType(row["type"])
	if err != nil {
		return TwitchGoalObservation{}, err
	}
	description := twitchDescription(row["description"])
	current, err := twitchCount(row["current_amount"])
	if err != nil {
		return TwitchGoalObservation{}, err
	}
	target, err := twitchCount(row["target_amount"])
	if err != nil {
		return TwitchGoalObservation{}, err
	}
	if target < 1 {
		target = 1
	}
	startedAt, err := twitchTime(row["created_at"])
	if err != nil {
		return TwitchGoalObservation{}, err
	}
	return TwitchGoalObservation{
		ID:          id,
		Type:        typ,
		Description: description,
		Current:     current,
		Target:      target,
		StartedAt:   startedAt,
		Kind:        "",
	}, nil
}

const (
	twitchReceiptsLimit     = 20
	twitchMaxGoals          = 20
	twitchKeepMs            = 86_400_000
	twitchHelixEventGraceMs = 30_000
	twitchLateCrossingMs    = 10 * 60_000
	twitchEndedVisibleMs    = 2 * 3_600_000
	twitchGoalStartFutureMs = 5000
)

func emptyStoredTwitchGoals() *StoredTwitchGoals {
	return &StoredTwitchGoals{Goals: make([]TwitchGoal, 0), Receipts: make([]string, 0)}
}

func cloneTwitchGoal(goal TwitchGoal) TwitchGoal {
	goal.Achieved = cloneBoolPtr(goal.Achieved)
	goal.EndedAt = cloneStringPtr(goal.EndedAt)
	goal.EventAt = cloneStringPtr(goal.EventAt)
	goal.SeenAt = cloneStringPtr(goal.SeenAt)
	goal.MissingSince = cloneStringPtr(goal.MissingSince)
	goal.AboveSeenAt = cloneStringPtr(goal.AboveSeenAt)
	goal.ReachedAt = cloneStringPtr(goal.ReachedAt)
	return goal
}

func cloneStoredTwitchGoals(stored *StoredTwitchGoals) *StoredTwitchGoals {
	if stored == nil {
		return nil
	}
	goals := make([]TwitchGoal, len(stored.Goals))
	for i, goal := range stored.Goals {
		goals[i] = cloneTwitchGoal(goal)
	}
	receipts := make([]string, len(stored.Receipts))
	copy(receipts, stored.Receipts)
	return &StoredTwitchGoals{
		Goals:     goals,
		Receipts:  receipts,
		Access:    stored.Access,
		CheckedAt: cloneStringPtr(stored.CheckedAt),
	}
}

func optionalTruthy(value *string) bool {
	return value != nil && *value != ""
}

func pruneTwitchGoals(goals []TwitchGoal, now int64) []TwitchGoal {
	kept := make([]TwitchGoal, 0, len(goals))
	for _, goal := range goals {
		if goal.Phase == TwitchGoalPhaseActive {
			kept = append(kept, cloneTwitchGoal(goal))
			continue
		}
		var timestamp *string
		if goal.Phase == TwitchGoalPhaseEnded {
			if goal.EndedAt != nil {
				timestamp = goal.EndedAt
			} else {
				timestamp = goal.EventAt
			}
		} else {
			timestamp = goal.MissingSince
		}
		if timestamp == nil {
			continue
		}
		ms, ok := wire.ParseJSTimeMs(*timestamp)
		if !ok {
			// now - NaN < keep is false.
			continue
		}
		if float64(now)-float64(ms) < twitchKeepMs {
			kept = append(kept, cloneTwitchGoal(goal))
		}
	}
	sort.SliceStable(kept, func(i, j int) bool {
		a := jsParseMs(kept[i].StartedAt)
		b := jsParseMs(kept[j].StartedAt)
		if math.IsNaN(a) || math.IsNaN(b) {
			return false
		}
		return b < a
	})
	if len(kept) > twitchMaxGoals {
		kept = kept[:twitchMaxGoals]
	}
	return kept
}

func reachTwitchGoal(goal *TwitchGoal, at string, byEvent bool) {
	achieved := goal.Achieved != nil && *goal.Achieved
	if optionalTruthy(goal.ReachedAt) || !(goal.Current >= goal.Target || achieved) {
		return
	}
	if !byEvent && goal.SeenBelow {
		if goal.AboveSeenAt == nil {
			copied := at
			goal.AboveSeenAt = &copied
		}
		return
	}
	chosen := at
	if optionalTruthy(goal.AboveSeenAt) && jsParseMs(*goal.AboveSeenAt) < jsParseMs(at) {
		chosen = *goal.AboveSeenAt
	}
	by := "baseline"
	if byEvent && goal.SeenBelow && !(optionalTruthy(goal.AboveSeenAt) && jsParseMs(at)-jsParseMs(*goal.AboveSeenAt) > twitchLateCrossingMs) {
		by = "event"
	}
	goal.ReachedAt = &chosen
	goal.ReachedBy = by
}

// ReduceTwitchGoalEvent applies one event with duplicate/order/idempotency rules.
func ReduceTwitchGoalEvent(stored *StoredTwitchGoals, next TwitchGoalObservation, at string, receipt string, now int64) *StoredTwitchGoals {
	state := stored
	if state == nil {
		state = emptyStoredTwitchGoals()
	}
	if slices.Contains(state.Receipts, receipt) {
		return nil
	}
	goals := make([]TwitchGoal, len(state.Goals))
	for i, goal := range state.Goals {
		goals[i] = cloneTwitchGoal(goal)
	}
	oldIndex := -1
	for i := range goals {
		if goals[i].ID == next.ID {
			oldIndex = i
			break
		}
	}
	var old *TwitchGoal
	if oldIndex >= 0 {
		oldCopy := cloneTwitchGoal(goals[oldIndex])
		old = &oldCopy
	}
	var goal TwitchGoal
	if old != nil {
		if old.Phase == TwitchGoalPhaseEnded {
			return nil
		}
		goal = cloneTwitchGoal(*old)
	} else {
		goal = TwitchGoal{
			ID:          next.ID,
			Type:        next.Type,
			Description: next.Description,
			Current:     next.Current,
			Target:      next.Target,
			StartedAt:   next.StartedAt,
			Phase:       TwitchGoalPhaseActive,
		}
	}
	ending := next.Kind == "end"
	if old != nil && optionalTruthy(old.EventAt) && !ending && jsParseMs(at) < jsParseMs(*old.EventAt) {
		return nil
	}
	if old != nil && (!optionalTruthy(old.EventAt) || jsParseMs(at) >= jsParseMs(*old.EventAt) || ending) {
		goal.Current = next.Current
		goal.Target = next.Target
		goal.Description = next.Description
	}
	if old == nil || !optionalTruthy(goal.EventAt) || jsParseMs(at) > jsParseMs(*goal.EventAt) {
		eventAt := at
		goal.EventAt = &eventAt
	}
	if ending {
		goal.Phase = TwitchGoalPhaseEnded
		goal.Achieved = cloneBoolPtr(next.Achieved)
		endedAt := at
		if next.EndedAt != nil {
			endedAt = *next.EndedAt
		}
		goal.EndedAt = &endedAt
		goal.MissingSince = nil
	} else if goal.Phase == TwitchGoalPhaseMissing && optionalTruthy(goal.MissingSince) && jsParseMs(at) > jsParseMs(*goal.MissingSince) {
		goal.Phase = TwitchGoalPhaseActive
		goal.MissingSince = nil
	}
	reachAt := at
	if ending && goal.Achieved != nil && *goal.Achieved {
		if goal.EndedAt != nil {
			reachAt = *goal.EndedAt
		}
	}
	reachTwitchGoal(&goal, reachAt, true)
	if ending && !optionalTruthy(goal.ReachedAt) && optionalTruthy(goal.AboveSeenAt) {
		reached := *goal.AboveSeenAt
		goal.ReachedAt = &reached
		goal.ReachedBy = "baseline"
	}
	if next.Current < next.Target && !(ending && goal.Achieved != nil && *goal.Achieved) {
		goal.SeenBelow = true
	}
	if oldIndex >= 0 {
		goals[oldIndex] = goal
	} else {
		goals = append(goals, goal)
	}
	receipts := make([]string, 0, len(state.Receipts)+1)
	receipts = append(receipts, receipt)
	receipts = append(receipts, state.Receipts...)
	if len(receipts) > twitchReceiptsLimit {
		receipts = receipts[:twitchReceiptsLimit]
	}
	return &StoredTwitchGoals{
		Goals:     pruneTwitchGoals(goals, now),
		Receipts:  receipts,
		Access:    state.Access,
		CheckedAt: cloneStringPtr(state.CheckedAt),
	}
}

// ReduceTwitchGoalsHelix merges active Helix goal rows with event state.
func ReduceTwitchGoalsHelix(stored *StoredTwitchGoals, rows []TwitchGoalObservation, fetchedAt string, now int64) *StoredTwitchGoals {
	state := stored
	if state == nil {
		state = emptyStoredTwitchGoals()
	}
	goals := make([]TwitchGoal, len(state.Goals))
	for i, goal := range state.Goals {
		goals[i] = cloneTwitchGoal(goal)
	}
	fetchedMs := jsParseMs(fetchedAt)
	listed := make(map[string]bool, len(rows))
	for _, row := range rows {
		listed[row.ID] = true
		index := -1
		for i := range goals {
			if goals[i].ID == row.ID {
				index = i
				break
			}
		}
		var goal TwitchGoal
		if index >= 0 {
			if goals[index].Phase == TwitchGoalPhaseEnded {
				continue
			}
			goal = cloneTwitchGoal(goals[index])
			if !optionalTruthy(goal.EventAt) || fetchedMs-jsParseMs(*goal.EventAt) > twitchHelixEventGraceMs {
				goal.Current = row.Current
				goal.Target = row.Target
				goal.Description = row.Description
			}
		} else {
			goal = TwitchGoal{
				ID:          row.ID,
				Type:        row.Type,
				Description: row.Description,
				Current:     row.Current,
				Target:      row.Target,
				StartedAt:   row.StartedAt,
				Phase:       TwitchGoalPhaseActive,
			}
		}
		seenAt := fetchedAt
		goal.SeenAt = &seenAt
		if goal.Phase == TwitchGoalPhaseMissing {
			goal.Phase = TwitchGoalPhaseActive
			goal.MissingSince = nil
		}
		reachTwitchGoal(&goal, fetchedAt, false)
		if goal.Current < goal.Target {
			goal.SeenBelow = true
		}
		if index >= 0 {
			goals[index] = goal
		} else {
			goals = append(goals, goal)
		}
	}
	for i := range goals {
		goal := &goals[i]
		if goal.Phase != TwitchGoalPhaseActive || listed[goal.ID] {
			continue
		}
		if jsParseMs(goal.StartedAt) > fetchedMs-twitchGoalStartFutureMs {
			continue
		}
		if optionalTruthy(goal.EventAt) && jsParseMs(*goal.EventAt) > fetchedMs-twitchGoalStartFutureMs {
			continue
		}
		goal.Phase = TwitchGoalPhaseMissing
		missingSince := fetchedAt
		goal.MissingSince = &missingSince
	}
	receipts := make([]string, len(state.Receipts))
	copy(receipts, state.Receipts)
	checkedAt := fetchedAt
	return &StoredTwitchGoals{
		Goals:     pruneTwitchGoals(goals, now),
		Receipts:  receipts,
		Access:    "ok",
		CheckedAt: &checkedAt,
	}
}

// TwitchGoalsPermission records a 401/403 permission answer keeping known goals.
func TwitchGoalsPermission(stored *StoredTwitchGoals, at string) *StoredTwitchGoals {
	var base *StoredTwitchGoals
	if stored == nil {
		base = emptyStoredTwitchGoals()
	} else {
		base = cloneStoredTwitchGoals(stored)
	}
	checkedAt := at
	base.Access = "permission"
	base.CheckedAt = &checkedAt
	return base
}

// VisibleTwitchGoal is a visible Twitch goal with its computed status.
type VisibleTwitchGoal struct {
	TwitchGoal
	Status TwitchGoalStatus `json:"status"`
}

// VisibleTwitchGoals filters active goals and ended goals for two hours.
func VisibleTwitchGoals(stored *StoredTwitchGoals, now int64) []VisibleTwitchGoal {
	if stored == nil {
		return []VisibleTwitchGoal{}
	}
	out := make([]VisibleTwitchGoal, 0, len(stored.Goals))
	for _, goal := range stored.Goals {
		visible := goal.Phase == TwitchGoalPhaseActive
		if goal.Phase == TwitchGoalPhaseEnded {
			visible = float64(now)-jsParseOptionalMs(goal.EndedAt) < twitchEndedVisibleMs
		}
		if !visible {
			continue
		}
		status := TwitchGoalStatusActive
		if goal.Phase == TwitchGoalPhaseEnded {
			status = TwitchGoalStatusEnded
		} else if goal.Current >= goal.Target {
			status = TwitchGoalStatusReached
		}
		out = append(out, VisibleTwitchGoal{TwitchGoal: cloneTwitchGoal(goal), Status: status})
	}
	sort.SliceStable(out, func(i, j int) bool {
		iEnded := out[i].Status == TwitchGoalStatusEnded
		jEnded := out[j].Status == TwitchGoalStatusEnded
		if iEnded != jEnded {
			return !iEnded
		}
		a := jsParseMs(out[i].StartedAt)
		b := jsParseMs(out[j].StartedAt)
		if math.IsNaN(a) || math.IsNaN(b) {
			return false
		}
		return b < a
	})
	return out
}

// TwitchGoalViews projects visible goals with millisecond timestamps.
func TwitchGoalViews(stored *StoredTwitchGoals, now int64) []TwitchGoalView {
	visible := VisibleTwitchGoals(stored, now)
	views := make([]TwitchGoalView, 0, len(visible))
	for _, goal := range visible {
		var endedAt *int64
		if optionalTruthy(goal.EndedAt) {
			if ms, ok := wire.ParseJSTimeMs(*goal.EndedAt); ok {
				endedAt = &ms
			}
		}
		startedAt, _ := wire.ParseJSTimeMs(goal.StartedAt)
		views = append(views, TwitchGoalView{
			ID:          goal.ID,
			Type:        goal.Type,
			Description: goal.Description,
			Current:     goal.Current,
			Target:      goal.Target,
			Percent:     percentOf(goal.Current, goal.Target),
			Status:      goal.Status,
			Achieved:    cloneBoolPtr(goal.Achieved),
			StartedAt:   startedAt,
			EndedAt:     endedAt,
		})
	}
	return views
}

// PublicTwitchGoals projects Twitch goals for custom widgets.
func PublicTwitchGoals(goals []TwitchGoalView) []PublicTwitchGoal {
	out := make([]PublicTwitchGoal, 0, len(goals))
	for _, goal := range goals {
		name := goal.Description
		if name == "" {
			name = twitchGoalTypeNames[goal.Type]
		}
		out = append(out, PublicTwitchGoal{
			ID:            goal.ID,
			Source:        "twitch",
			TwitchType:    goal.Type,
			Name:          name,
			Metric:        TwitchGoalMetric[goal.Type],
			Mode:          "twitch",
			Target:        goal.Target,
			Current:       goal.Current,
			Percent:       math.Floor(goal.Percent*10+0.5) / 10,
			Currency:      nil,
			Status:        goal.Status,
			Achieved:      cloneBoolPtr(goal.Achieved),
			StartsAt:      goal.StartedAt,
			EndsAt:        cloneInt64Ptr(goal.EndedAt),
			WindowSeconds: nil,
			Period:        nil,
		})
	}
	return out
}

// TwitchGoalAmount is one StreamElements data amount.
type TwitchGoalAmount struct {
	Amount int64 `json:"amount"`
}

// TwitchGoalSource is one StreamElements source entry.
type TwitchGoalSource struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// SeTwitchGoalsResult is the StreamElements goal projection.
type SeTwitchGoalsResult struct {
	Data    map[string]TwitchGoalAmount `json:"data"`
	Sources map[string]TwitchGoalSource `json:"sources"`
}

var seTwitchTypes = []struct {
	Key   string
	Types []TwitchGoalType
}{
	{Key: "follower-goal", Types: []TwitchGoalType{"follow"}},
	{Key: "subscriber-goal", Types: []TwitchGoalType{"new_subscription_count", "subscription_count", "new_subscription", "subscription"}},
	{Key: "cheer-goal", Types: []TwitchGoalType{"new_bit"}},
	{Key: "tip-goal", Types: []TwitchGoalType{}},
}

// SeTwitchGoals builds StreamElements goal keys for Twitch-sourced layers.
func SeTwitchGoals(goals []TwitchGoalView) SeTwitchGoalsResult {
	result := SeTwitchGoalsResult{
		Data:    make(map[string]TwitchGoalAmount),
		Sources: make(map[string]TwitchGoalSource),
	}
	for _, entry := range seTwitchTypes {
		pick := func(status TwitchGoalStatus) *TwitchGoalView {
			for _, typ := range entry.Types {
				for i := range goals {
					if goals[i].Type == typ && goals[i].Status == status {
						return &goals[i]
					}
				}
			}
			return nil
		}
		goal := pick(TwitchGoalStatusActive)
		if goal == nil {
			goal = pick(TwitchGoalStatusReached)
		}
		if goal == nil {
			result.Data[entry.Key] = TwitchGoalAmount{Amount: 0}
			continue
		}
		result.Data[entry.Key] = TwitchGoalAmount{Amount: goal.Current}
		name := goal.Description
		if name == "" {
			name = twitchGoalTypeNames[goal.Type]
		}
		result.Sources[entry.Key] = TwitchGoalSource{ID: goal.ID, Name: name, Status: string(goal.Status)}
	}
	return result
}
