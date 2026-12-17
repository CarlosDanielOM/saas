package goals

import (
	"fmt"
	"math"
	"regexp"
	"unicode/utf8"
)

// GoalMetric, GoalMode, GoalPlan and GoalAction mirror goals/model.ts.
type GoalMetric string

const (
	GoalMetricFollows  GoalMetric = "follows"
	GoalMetricSubs     GoalMetric = "subs"
	GoalMetricBits     GoalMetric = "bits"
	GoalMetricCurrency GoalMetric = "currency"
)

type GoalMode string

const (
	GoalModeTotal   GoalMode = "total"
	GoalModeCurrent GoalMode = "current"
	GoalModeFixed   GoalMode = "fixed"
	GoalModeRolling GoalMode = "rolling"
	GoalModeMonthly GoalMode = "monthly"
)

type GoalPlan string

const (
	GoalPlanFree    GoalPlan = "free"
	GoalPlanPremium GoalPlan = "premium"
	GoalPlanPro     GoalPlan = "pro"
)

type GoalActionType string

const (
	GoalActionMessage GoalActionType = "message"
	GoalActionAST     GoalActionType = "ast"
)

type GoalAction struct {
	Type GoalActionType `json:"type"`
	Text string         `json:"text"`
}

type GoalActions struct {
	Completion *GoalAction `json:"completion,omitempty"`
	Failure    *GoalAction `json:"failure,omitempty"`
}

type GoalOutcomePhase string

const (
	GoalPhaseCompleted GoalOutcomePhase = "completed"
	GoalPhaseFailed    GoalOutcomePhase = "failed"
)

type GoalActionStatus string

const (
	GoalActionNone     GoalActionStatus = "none"
	GoalActionRunning  GoalActionStatus = "running"
	GoalActionFinished GoalActionStatus = "finished"
	GoalActionError    GoalActionStatus = "error"
	GoalActionUnknown  GoalActionStatus = "unknown"
)

type GoalSuppressed string

const (
	GoalSuppressedHistoricalCatchup GoalSuppressed = "historical_catchup"
	GoalSuppressedNotSeen           GoalSuppressed = "not_seen"
	GoalSuppressedPlan              GoalSuppressed = "plan"
)

// GoalOutcome is one persisted transition outcome.
type GoalOutcome struct {
	Phase            GoalOutcomePhase `json:"phase"`
	Sequence         int64            `json:"sequence"`
	At               int64            `json:"at"`
	ActionStatus     GoalActionStatus `json:"actionStatus"`
	ActionSuppressed GoalSuppressed   `json:"actionSuppressed,omitempty"`
}

// TwitchGoalAction is an action saved on a Twitch goal rule with its saved time.
type TwitchGoalAction struct {
	GoalAction
	ArmedAt int64 `json:"armedAt"`
}

// TwitchGoalRule holds actions for one Twitch goal type.
type TwitchGoalRule struct {
	Type       TwitchGoalType    `json:"type"`
	Completion *TwitchGoalAction `json:"completion,omitempty"`
	Failure    *TwitchGoalAction `json:"failure,omitempty"`
}

// Goal is one stored custom goal.
type Goal struct {
	ID            string        `json:"id"`
	Name          string        `json:"name"`
	Metric        GoalMetric    `json:"metric"`
	Mode          GoalMode      `json:"mode"`
	Target        int64         `json:"target"`
	CreatedAt     int64         `json:"createdAt"`
	StartsAt      int64         `json:"startsAt"`
	Actions       *GoalActions  `json:"actions,omitempty"`
	EndsAt        *int64        `json:"endsAt,omitempty"`
	WindowSeconds *int64        `json:"windowSeconds,omitempty"`
	Currency      *GoalCurrency `json:"currency,omitempty"`
	TimeZone      string        `json:"timeZone,omitempty"`
}

// GoalLimit returns the per-plan goal quota: free 2, premium 3, pro 4.
func GoalLimit(plan GoalPlan) int {
	switch plan {
	case GoalPlanPremium:
		return 3
	case GoalPlanPro:
		return 4
	default:
		return 2
	}
}

// GoalMetrics lists the metrics available on a plan.
func GoalMetrics(plan GoalPlan) []GoalMetric {
	if plan == GoalPlanFree {
		return []GoalMetric{GoalMetricFollows, GoalMetricSubs}
	}
	return []GoalMetric{GoalMetricFollows, GoalMetricSubs, GoalMetricBits, GoalMetricCurrency}
}

func metricAllowed(plan GoalPlan, metric GoalMetric) bool {
	for _, allowed := range GoalMetrics(plan) {
		if allowed == metric {
			return true
		}
	}
	return false
}

// GoalLabel validates and trims a goal name (1-80 Unicode code points).
func GoalLabel(value any) (string, error) {
	text, ok := value.(string)
	if !ok || !utf8.ValidString(text) {
		return "", goalError("invalid", "Name must be 1–80 characters")
	}
	trimmed := trimJS(text)
	if trimmed == "" || runeLength(trimmed) > 80 {
		return "", goalError("invalid", "Name must be 1–80 characters")
	}
	return trimmed, nil
}

// GoalInteger validates a safe integer in [1, max] (max defaults to 1e9).
func GoalInteger(value any, max ...int64) (int64, error) {
	limit := int64(1_000_000_000)
	if len(max) > 0 {
		limit = max[0]
	}
	number, ok := safeIntegerValue(value)
	if !ok || number < 1 || number > limit {
		return 0, goalError("invalid", fmt.Sprintf("Expected an integer between 1 and %d", limit))
	}
	return number, nil
}

var goalTimestampPattern = regexp.MustCompile(`^\d{4}-\d\d-\d\dT.*(?:Z|[+-]\d\d:\d\d)$`)

func parseGoalTimestamp(value any) (int64, error) {
	text, ok := value.(string)
	if !ok || !utf8.ValidString(text) || !goalTimestampPattern.MatchString(text) {
		return 0, goalError("invalid", "Expected a date with timezone")
	}
	ms, ok := parseJSTimeMs(text)
	if !ok {
		return 0, goalError("invalid", "Expected a date with timezone")
	}
	return ms, nil
}

// NewGoal validates and builds a new goal as goals/model.ts newGoal does.
func NewGoal(value any, plan GoalPlan, id string, now int64) (*Goal, error) {
	input, err := objectValue(value)
	if err != nil {
		return nil, err
	}
	metricValue, _ := input["metric"].(string)
	metric := GoalMetric(metricValue)
	switch metric {
	case GoalMetricFollows, GoalMetricSubs, GoalMetricBits, GoalMetricCurrency:
	default:
		return nil, goalError("invalid", "Unknown metric")
	}
	if !metricAllowed(plan, metric) {
		return nil, goalError("plan_required", "Bits and currency goals require Premium", 403)
	}
	modeValue, _ := input["mode"].(string)
	mode := GoalMode(modeValue)
	switch mode {
	case GoalModeTotal, GoalModeCurrent, GoalModeFixed, GoalModeRolling, GoalModeMonthly:
	default:
		return nil, goalError("invalid", "Unknown counting mode")
	}
	if mode == GoalModeCurrent && (metric == GoalMetricBits || metric == GoalMetricCurrency) {
		return nil, goalError("invalid", "Current total is only available for follows and subscriptions")
	}
	name, err := GoalLabel(input["name"])
	if err != nil {
		return nil, err
	}
	target, err := GoalInteger(input["target"])
	if err != nil {
		return nil, err
	}
	goal := &Goal{
		ID:        id,
		Name:      name,
		Metric:    metric,
		Mode:      mode,
		Target:    target,
		CreatedAt: now,
		StartsAt:  now,
	}
	if metric == GoalMetricCurrency {
		currency, err := ParseGoalCurrency(input["currency"])
		if err != nil {
			return nil, err
		}
		goal.Currency = currency
	} else if mapHasKey(input, "currency") {
		return nil, goalError("invalid", "Currency settings require a currency goal")
	}
	if mode == GoalModeMonthly {
		timeZone, err := GoalTimeZone(input["timeZone"])
		if err != nil {
			return nil, err
		}
		goal.TimeZone = timeZone
	} else if mapHasKey(input, "timeZone") {
		return nil, goalError("invalid", "Time zone requires a monthly goal")
	}
	if mode == GoalModeFixed {
		startsAt, err := parseGoalTimestamp(input["startsAt"])
		if err != nil {
			return nil, err
		}
		endsAt, err := parseGoalTimestamp(input["endsAt"])
		if err != nil {
			return nil, err
		}
		if startsAt < now-60_000 || endsAt <= max64(now, startsAt) {
			return nil, goalError("invalid", "Choose a current or future period with an end after its start")
		}
		if startsAt < now {
			startsAt = now
		}
		goal.StartsAt = startsAt
		goal.EndsAt = &endsAt
	}
	if mode == GoalModeRolling {
		window, err := GoalInteger(input["windowSeconds"], 90*86400)
		if err != nil {
			return nil, err
		}
		goal.WindowSeconds = &window
	}
	actionsValue, actionsPresent := input["actions"]
	if actionsPresent && actionsValue == nil {
		return nil, goalError("invalid", "Expected an object")
	}
	actions := &GoalActions{}
	if actionsPresent {
		actions, err = ParseGoalActions(actionsValue, mode)
		if err != nil {
			return nil, err
		}
	}
	goal.Actions = actions
	return goal, nil
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// Eligible reports whether an event at occurredAt counts toward goal at now.
func Eligible(goal Goal, occurredAt, now int64) bool {
	if goal.Mode == GoalModeCurrent {
		return false
	}
	if occurredAt < goal.StartsAt || occurredAt > now {
		return false
	}
	if goal.Mode == GoalModeFixed {
		if goal.EndsAt == nil {
			return false
		}
		return occurredAt < *goal.EndsAt
	}
	if goal.Mode == GoalModeRolling {
		if goal.WindowSeconds == nil {
			return false
		}
		return occurredAt > now-*goal.WindowSeconds*1000
	}
	return true
}

// ParseGoalActions validates and trims completion/failure actions. A nil value
// represents the baseline undefined and yields an empty GoalActions.
func ParseGoalActions(value any, mode GoalMode) (*GoalActions, error) {
	if value == nil {
		return &GoalActions{}, nil
	}
	input, err := objectValue(value)
	if err != nil {
		return nil, err
	}
	if hasUnknownKeys(input, "completion", "failure") {
		return nil, goalError("invalid", "Unknown goal action")
	}
	actions := &GoalActions{}
	for _, key := range []string{"completion", "failure"} {
		actionValue, present := input[key]
		if !present || actionValue == nil {
			if present {
				// JSON null is not undefined and fails object().
				return nil, goalError("invalid", "Expected an object")
			}
			continue
		}
		if key == "failure" && mode != GoalModeFixed && mode != GoalModeRolling && mode != GoalModeMonthly {
			return nil, goalError("invalid", "Failure actions require a fixed, rolling or monthly goal")
		}
		action, err := objectValue(actionValue)
		if err != nil {
			return nil, err
		}
		if hasUnknownKeys(action, "type", "text") {
			return nil, goalError("invalid", "Choose a message or AST action")
		}
		actionType, _ := action["type"].(string)
		if actionType != string(GoalActionMessage) && actionType != string(GoalActionAST) {
			return nil, goalError("invalid", "Choose a message or AST action")
		}
		maxLength := 500
		if actionType == string(GoalActionAST) {
			maxLength = 4000
		}
		text, ok := action["text"].(string)
		if !ok || !utf8.ValidString(text) {
			return nil, goalError("invalid", fmt.Sprintf("Action text must be 1–%d characters", maxLength))
		}
		trimmed := trimJS(text)
		if trimmed == "" || runeLength(trimmed) > maxLength {
			return nil, goalError("invalid", fmt.Sprintf("Action text must be 1–%d characters", maxLength))
		}
		parsed := &GoalAction{Type: GoalActionType(actionType), Text: trimmed}
		if key == "completion" {
			actions.Completion = parsed
		} else {
			actions.Failure = parsed
		}
	}
	return actions, nil
}

// NextGoalOutcome computes the next transition phase (or nil).
func NextGoalOutcome(goal Goal, current int64, previous *GoalOutcome, now int64) *GoalOutcomePhase {
	if now < goal.StartsAt {
		return nil
	}
	if previous != nil && goal.Mode != GoalModeRolling {
		return nil
	}
	if current >= goal.Target {
		if previous != nil && previous.Phase == GoalPhaseCompleted {
			return nil
		}
		phase := GoalPhaseCompleted
		return &phase
	}
	if goal.Mode == GoalModeFixed && goal.EndsAt != nil && now >= *goal.EndsAt {
		phase := GoalPhaseFailed
		return &phase
	}
	if goal.Mode == GoalModeRolling && previous != nil && previous.Phase == GoalPhaseCompleted {
		phase := GoalPhaseFailed
		return &phase
	}
	return nil
}

// TwitchGoalRuleFrom validates one Twitch goal rule. previous preserves
// armedAt while an action is unchanged.
func TwitchGoalRuleFrom(typ TwitchGoalType, value any, previous *TwitchGoalRule, now int64) (*TwitchGoalRule, error) {
	input, err := objectValue(value)
	if err != nil {
		return nil, err
	}
	if hasUnknownKeys(input, "actions") {
		return nil, goalError("invalid", "Only actions can be saved for a Twitch goal")
	}
	rawActions := input["actions"]
	if rawActions == nil {
		rawActions = map[string]any{}
	}
	actions, err := ParseGoalActions(rawActions, GoalModeFixed)
	if err != nil {
		return nil, err
	}
	rule := &TwitchGoalRule{Type: typ}
	for _, key := range []string{"completion", "failure"} {
		var next *GoalAction
		if key == "completion" {
			next = actions.Completion
		} else {
			next = actions.Failure
		}
		if next == nil {
			continue
		}
		armedAt := now
		var old *TwitchGoalAction
		if previous != nil {
			if key == "completion" {
				old = previous.Completion
			} else {
				old = previous.Failure
			}
		}
		if old != nil && old.Type == next.Type && old.Text == next.Text {
			armedAt = old.ArmedAt
		}
		saved := &TwitchGoalAction{GoalAction: GoalAction{Type: next.Type, Text: next.Text}, ArmedAt: armedAt}
		if key == "completion" {
			rule.Completion = saved
		} else {
			rule.Failure = saved
		}
	}
	if rule.Completion == nil && rule.Failure == nil {
		return nil, nil
	}
	return rule, nil
}

func percentOf(current, target int64) float64 {
	return math.Min(100, float64(current)/float64(target)*100)
}

func normalizePlanString(value string) GoalPlan {
	switch value {
	case "premium":
		return GoalPlanPremium
	case "pro":
		return GoalPlanPro
	default:
		return GoalPlanFree
	}
}
