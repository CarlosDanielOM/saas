package goals

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const goalRunningUnknownAfterMs = 300_000

func monthlyOutcomeKey(goalID, periodKey string) string {
	return goalID + ":" + periodKey
}

func twitchOutcomeKey(goalID string) string {
	return "twitch:" + goalID
}

func cloneGoalOutcome(outcome GoalOutcome) GoalOutcome {
	return outcome
}

// GoalPlan resolves the channel owner's plan tier.
func (c *Client) GoalPlan(ctx context.Context, channelID string) (GoalPlan, error) {
	ctx = normalizeGoalContext(ctx)
	store, err := c.resolveStore(ctx, "goals")
	if err != nil {
		return "", err
	}
	return c.goalPlanWithStore(ctx, store, channelID)
}

func (c *Client) goalPlanWithStore(ctx context.Context, store Store, channelID string) (GoalPlan, error) {
	plan, found, err := store.FindUserPlan(ctx, channelID)
	if err != nil {
		return "", err
	}
	if !found {
		return "", goalError("not_found", "Channel not found", 404)
	}
	return normalizePlanString(plan), nil
}

// GoalContributionTotal sums eligible contributions for one goal.
func (c *Client) GoalContributionTotal(ctx context.Context, channelID string, goal Goal, nowMs int64, period *GoalMonth) (int64, error) {
	ctx = normalizeGoalContext(ctx)
	store, err := c.resolveStore(ctx, "goals")
	if err != nil {
		return 0, err
	}
	return c.goalContributionTotalWithStore(ctx, store, channelID, goal, nowMs, period)
}

func (c *Client) goalContributionTotalWithStore(ctx context.Context, store Store, channelID string, goal Goal, nowMs int64, period *GoalMonth) (int64, error) {
	from := goal.StartsAt
	if period != nil && period.StartsAt > from {
		from = period.StartsAt
	}
	bounds := bson.M{"$gte": float64(from)}
	if goal.Mode == GoalModeRolling && goal.WindowSeconds != nil {
		bounds["$gt"] = float64(nowMs - *goal.WindowSeconds*1000)
	}
	if period != nil {
		bounds["$lt"] = float64(period.EndsAt)
		bounds["$lte"] = float64(nowMs)
	} else {
		bounds["$lte"] = float64(nowMs)
		if goal.Mode == GoalModeFixed && goal.EndsAt != nil {
			bounds["$lt"] = float64(*goal.EndsAt)
		}
	}
	match := bson.M{"channel": channelID, "goal": goal.ID, "occurredAt": bounds}
	total, err := store.SumContributions(ctx, match)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(total) || math.IsInf(total, 0) || math.Trunc(total) != total || total < 0 || total > float64(maxSafeInteger) {
		return 0, goalError("invalid", "Goal total exceeds the safe integer limit")
	}
	return int64(total), nil
}

// SnapshotGoal is one goal row in the Goals-page snapshot.
type SnapshotGoal struct {
	Goal
	Period  *GoalMonth   `json:"period,omitempty"`
	Outcome *GoalOutcome `json:"outcome,omitempty"`
	Current int64        `json:"current"`
	Percent float64      `json:"percent"`
	Status  string       `json:"status"`
}

// SnapshotTwitch is the Twitch goals section of the snapshot.
type SnapshotTwitch struct {
	Access      string                      `json:"access"`
	Goals       []TwitchGoalViewWithOutcome `json:"goals"`
	Rules       []TwitchGoalRule            `json:"rules"`
	ActionTypes []TwitchGoalType            `json:"actionTypes"`
}

// Snapshot is the Goals-page projection returned by goalSnapshot.
type Snapshot struct {
	Plan       GoalPlan       `json:"plan"`
	Limit      int            `json:"limit"`
	Metrics    []GoalMetric   `json:"metrics"`
	Revision   int64          `json:"revision"`
	Goals      []SnapshotGoal `json:"goals"`
	Twitch     SnapshotTwitch `json:"twitch"`
	ServerTime int64          `json:"serverTime"`
}

// GoalSnapshot ports goals/service.ts goalSnapshot at nowMs.
func (c *Client) GoalSnapshot(ctx context.Context, channelID string, nowMs int64) (*Snapshot, error) {
	ctx = normalizeGoalContext(ctx)
	store, err := c.resolveStore(ctx, "goals")
	if err != nil {
		return nil, err
	}
	return c.goalSnapshotWithStore(ctx, store, channelID, nowMs)
}

func (c *Client) goalSnapshotWithStore(ctx context.Context, store Store, channelID string, nowMs int64) (*Snapshot, error) {
	plan, err := c.goalPlanWithStore(ctx, store, channelID)
	if err != nil {
		return nil, err
	}
	state, err := store.FindGoalSet(ctx, channelID)
	if err != nil {
		return nil, err
	}
	var storedTwitch *StoredTwitchGoals
	twitchDoc, twitchErr := store.ReadTwitchState(ctx, channelID+":twitchgoals")
	if twitchErr != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, twitchErr
		}
		// A failed Twitch goals read never hides the channel's own goals.
	} else if twitchDoc != nil {
		storedTwitch = twitchDoc.State
	}
	needsFollows := false
	needsSubs := false
	if state != nil {
		for _, goal := range state.Goals {
			if goal.Mode != GoalModeCurrent {
				continue
			}
			if goal.Metric == GoalMetricFollows {
				needsFollows = true
			} else if goal.Metric == GoalMetricSubs {
				needsSubs = true
			}
		}
	}
	var follows, subs int64
	if needsFollows {
		follows, err = store.CountActiveFollows(ctx, channelID)
		if err != nil {
			return nil, err
		}
	}
	if needsSubs {
		subs, err = store.CountActiveSubscriptions(ctx, channelID)
		if err != nil {
			return nil, err
		}
	}
	goals := make([]SnapshotGoal, 0)
	if state != nil {
		goals = make([]SnapshotGoal, 0, len(state.Goals))
		for _, goal := range state.Goals {
			var period *GoalMonth
			if goal.Mode == GoalModeMonthly {
				month, err := GoalMonthAt(nowMs, goal.TimeZone)
				if err != nil {
					return nil, err
				}
				period = &month
			}
			var current int64
			if goal.Mode == GoalModeCurrent {
				if goal.Metric == GoalMetricFollows {
					current = follows
				} else {
					current = subs
				}
			} else {
				total, err := c.goalContributionTotalWithStore(ctx, store, channelID, goal, nowMs, period)
				if err != nil {
					return nil, err
				}
				current = total
			}
			outcomeKey := goal.ID
			if period != nil {
				outcomeKey = monthlyOutcomeKey(goal.ID, period.Key)
			}
			var outcome *GoalOutcome
			if stored, ok := state.Outcomes[outcomeKey]; ok {
				copied := cloneGoalOutcome(stored)
				if copied.ActionStatus == GoalActionRunning && nowMs-copied.At > goalRunningUnknownAfterMs {
					copied.ActionStatus = GoalActionUnknown
				}
				outcome = &copied
			}
			status := "active"
			if nowMs < goal.StartsAt {
				status = "scheduled"
			} else if current >= goal.Target {
				status = "reached"
			} else if goal.Mode == GoalModeFixed && goal.EndsAt != nil && nowMs >= *goal.EndsAt {
				status = "ended"
			}
			goals = append(goals, SnapshotGoal{
				Goal:    goal,
				Period:  period,
				Outcome: outcome,
				Current: current,
				Percent: percentOf(current, goal.Target),
				Status:  status,
			})
		}
	}
	access := "unknown"
	if storedTwitch != nil && storedTwitch.Access != "" {
		access = storedTwitch.Access
	}
	views := TwitchGoalViews(storedTwitch, nowMs)
	twitchGoals := make([]TwitchGoalViewWithOutcome, 0, len(views))
	for _, view := range views {
		item := TwitchGoalViewWithOutcome{TwitchGoalView: view}
		if state != nil {
			if stored, ok := state.Outcomes[twitchOutcomeKey(view.ID)]; ok {
				copied := cloneGoalOutcome(stored)
				if copied.ActionStatus == GoalActionRunning && nowMs-copied.At > goalRunningUnknownAfterMs {
					copied.ActionStatus = GoalActionUnknown
				}
				item.Outcome = &copied
			}
		}
		twitchGoals = append(twitchGoals, item)
	}
	rules := make([]TwitchGoalRule, 0)
	if state != nil && state.TwitchActions != nil {
		rules = append(rules, state.TwitchActions...)
	}
	revision := int64(0)
	if state != nil {
		revision = state.Revision
	}
	return &Snapshot{
		Plan:     plan,
		Limit:    GoalLimit(plan),
		Metrics:  GoalMetrics(plan),
		Revision: revision,
		Goals:    goals,
		Twitch: SnapshotTwitch{
			Access:      access,
			Goals:       twitchGoals,
			Rules:       rules,
			ActionTypes: TwitchGoalTypesFor(plan),
		},
		ServerTime: nowMs,
	}, nil
}

// GoalChangeResult is what changeGoal saves and returns.
type GoalChangeResult struct {
	Revision int64  `json:"revision"`
	Goals    []Goal `json:"goals"`
	ID       string `json:"id"`
}

func goalRevisionConflict() error {
	return goalError("conflict", "Goals changed. Refresh and try again.", 409)
}

func randomGoalID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("%d", 0)
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
}

// ChangeGoal ports goals/service.ts changeGoal (create, edit, delete).
func (c *Client) ChangeGoal(ctx context.Context, channelID, action string, input any, expectedRevision int64, id string) (GoalChangeResult, error) {
	ctx = normalizeGoalContext(ctx)
	store, err := c.resolveStore(ctx, "goals")
	if err != nil {
		return GoalChangeResult{}, err
	}
	plan, err := c.goalPlanWithStore(ctx, store, channelID)
	if err != nil {
		return GoalChangeResult{}, err
	}
	state, err := store.FindGoalSet(ctx, channelID)
	if err != nil {
		return GoalChangeResult{}, err
	}
	currentRevision := int64(0)
	if state != nil {
		currentRevision = state.Revision
	}
	if currentRevision != expectedRevision {
		return GoalChangeResult{}, goalRevisionConflict()
	}
	goals := make([]Goal, 0)
	if state != nil {
		goals = append(goals, state.Goals...)
	}
	var createdMonthly *Goal
	createdID := ""
	resultID := id
	switch action {
	case "create":
		if len(goals) >= GoalLimit(plan) {
			return GoalChangeResult{}, goalError("limit", "Your plan goal limit has been reached", 409)
		}
		goal, err := NewGoal(input, plan, randomGoalID(), c.nowMs())
		if err != nil {
			return GoalChangeResult{}, err
		}
		goals = append(goals, *goal)
		createdID = goal.ID
		resultID = createdID
		if goal.Mode == GoalModeMonthly {
			createdMonthly = goal
		}
	case "edit":
		index := -1
		for i := range goals {
			if goals[i].ID == id {
				index = i
				break
			}
		}
		if index < 0 {
			return GoalChangeResult{}, goalError("not_found", "Goal not found", 404)
		}
		value, err := objectValue(input)
		if err != nil {
			return GoalChangeResult{}, err
		}
		if hasUnknownKeys(value, "name", "target", "actions") {
			return GoalChangeResult{}, goalError("invalid", "Only name, target and actions can be edited")
		}
		name, err := GoalLabel(value["name"])
		if err != nil {
			return GoalChangeResult{}, err
		}
		target, err := GoalInteger(value["target"])
		if err != nil {
			return GoalChangeResult{}, err
		}
		updated := goals[index]
		updated.Name = name
		updated.Target = target
		if actionsValue, present := value["actions"]; present {
			if actionsValue == nil {
				return GoalChangeResult{}, goalError("invalid", "Expected an object")
			}
			actions, err := ParseGoalActions(actionsValue, updated.Mode)
			if err != nil {
				return GoalChangeResult{}, err
			}
			updated.Actions = actions
		}
		goals[index] = updated
	case "delete":
		index := -1
		for i := range goals {
			if goals[i].ID == id {
				index = i
				break
			}
		}
		if index < 0 {
			return GoalChangeResult{}, goalError("not_found", "Goal not found", 404)
		}
		goals = append(goals[:index], goals[index+1:]...)
	default:
		return GoalChangeResult{}, goalError("invalid", "Unknown goal action")
	}
	unset := bson.M{}
	if action == "delete" {
		unset["outcomes."+id] = 1
		unset["monthlyCursors."+id] = 1
		if state != nil {
			for key := range state.Outcomes {
				if len(key) > len(id) && key[:len(id)] == id && key[len(id)] == ':' {
					unset["outcomes."+key] = 1
				}
			}
		}
	}
	if state == nil {
		document := bson.M{
			"_id":            channelID,
			"goals":          encodeGoals(goals),
			"revision":       float64(1),
			"monthlyCursors": bson.M{},
			"outcomes":       bson.M{},
		}
		if createdMonthly != nil {
			month, err := GoalMonthAt(createdMonthly.CreatedAt, createdMonthly.TimeZone)
			if err != nil {
				return GoalChangeResult{}, err
			}
			document["monthlyCursors"] = bson.M{createdMonthly.ID: month.Key}
		}
		if err := store.CreateGoalSet(ctx, document); err != nil {
			if errors.Is(err, ErrDuplicateKey) {
				return GoalChangeResult{}, goalRevisionConflict()
			}
			return GoalChangeResult{}, err
		}
	} else {
		set := bson.M{"goals": encodeGoals(goals)}
		if createdMonthly != nil {
			month, err := GoalMonthAt(createdMonthly.CreatedAt, createdMonthly.TimeZone)
			if err != nil {
				return GoalChangeResult{}, err
			}
			set["monthlyCursors."+createdMonthly.ID] = month.Key
		}
		update := bson.M{
			"$set": set,
			"$inc": bson.M{"revision": 1},
		}
		if len(unset) > 0 {
			update["$unset"] = unset
		}
		modified, err := store.UpdateGoalSet(ctx, bson.M{"_id": channelID, "revision": float64(expectedRevision)}, update)
		if err != nil {
			if errors.Is(err, ErrDuplicateKey) {
				return GoalChangeResult{}, goalRevisionConflict()
			}
			return GoalChangeResult{}, err
		}
		if !modified {
			return GoalChangeResult{}, goalRevisionConflict()
		}
	}
	if action == "delete" {
		if err := store.DeleteContributions(ctx, channelID, id); err != nil {
			return GoalChangeResult{}, err
		}
	}
	return GoalChangeResult{Revision: expectedRevision + 1, Goals: goals, ID: resultID}, nil
}

// ChangeTwitchGoalRule saves or removes actions for one Twitch goal type.
func (c *Client) ChangeTwitchGoalRule(ctx context.Context, channelID, goalType string, input any, expectedRevision int64) error {
	ctx = normalizeGoalContext(ctx)
	if !IsTwitchGoalType(goalType) {
		return goalError("invalid", "Unknown Twitch goal type")
	}
	store, err := c.resolveStore(ctx, "goals")
	if err != nil {
		return err
	}
	plan, err := c.goalPlanWithStore(ctx, store, channelID)
	if err != nil {
		return err
	}
	state, err := store.FindGoalSet(ctx, channelID)
	if err != nil {
		return err
	}
	currentRevision := int64(0)
	if state != nil {
		currentRevision = state.Revision
	}
	if currentRevision != expectedRevision {
		return goalRevisionConflict()
	}
	rules := make([]TwitchGoalRule, 0)
	if state != nil {
		rules = append(rules, state.TwitchActions...)
	}
	index := -1
	for i := range rules {
		if rules[i].Type == TwitchGoalType(goalType) {
			index = i
			break
		}
	}
	var previous *TwitchGoalRule
	if index >= 0 {
		copied := rules[index]
		previous = &copied
	}
	rule, err := TwitchGoalRuleFrom(TwitchGoalType(goalType), input, previous, c.nowMs())
	if err != nil {
		return err
	}
	if rule != nil {
		allowed := false
		for _, candidate := range TwitchGoalTypesFor(plan) {
			if candidate == rule.Type {
				allowed = true
				break
			}
		}
		if !allowed {
			return goalError("plan_required", "Actions on Twitch Bits and cheerer goals require Premium", 403)
		}
	}
	if index >= 0 {
		if rule != nil {
			rules[index] = *rule
		} else {
			rules = append(rules[:index], rules[index+1:]...)
		}
	} else if rule != nil {
		rules = append(rules, *rule)
	}
	if state == nil {
		document := bson.M{
			"_id":            channelID,
			"goals":          bson.A{},
			"revision":       float64(1),
			"monthlyCursors": bson.M{},
			"outcomes":       bson.M{},
			"twitchActions":  encodeTwitchRules(rules),
		}
		if err := store.CreateGoalSet(ctx, document); err != nil {
			if errors.Is(err, ErrDuplicateKey) {
				return goalRevisionConflict()
			}
			return err
		}
		return nil
	}
	update := bson.M{
		"$set": bson.M{"twitchActions": encodeTwitchRules(rules)},
		"$inc": bson.M{"revision": 1},
	}
	modified, err := store.UpdateGoalSet(ctx, bson.M{"_id": channelID, "revision": float64(expectedRevision)}, update)
	if err != nil {
		if errors.Is(err, ErrDuplicateKey) {
			return goalRevisionConflict()
		}
		return err
	}
	if !modified {
		return goalRevisionConflict()
	}
	return nil
}
