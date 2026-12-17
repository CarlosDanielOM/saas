package goals

import (
	"context"
	"errors"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/wire"
)

const (
	twitchActionMaxAgeMs = 6 * 3_600_000
	twitchOutcomeKeepMs  = 30 * 86_400_000
)

// SettleGoals evaluates every channel that has goals or Twitch rules,
// logging per-channel failures and returning the number of channels visited.
func (c *Client) SettleGoals(ctx context.Context) (int, error) {
	ctx = normalizeGoalContext(ctx)
	store, err := c.resolveStore(ctx, "goals-completion")
	if err != nil {
		return 0, err
	}
	visited := 0
	err = store.ForEachGoalChannel(ctx, func(channelID string) error {
		visited++
		if err := c.settleGoalChannel(ctx, store, channelID, c.nowMs()); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			c.logError(ctx, "goals", "Goal evaluation failed", map[string]any{"channel": channelID})
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return nil
	})
	if err != nil {
		return visited, err
	}
	return visited, nil
}

// SettleGoalChannel evaluates one channel at the client clock time.
func (c *Client) SettleGoalChannel(ctx context.Context, channelID string) error {
	return c.SettleGoalChannelAt(ctx, channelID, c.nowMs())
}

// SettleGoalChannelAt evaluates one channel at an explicit UTC millisecond time.
func (c *Client) SettleGoalChannelAt(ctx context.Context, channelID string, nowMs int64) error {
	ctx = normalizeGoalContext(ctx)
	store, err := c.resolveStore(ctx, "goals")
	if err != nil {
		return err
	}
	return c.settleGoalChannel(ctx, store, channelID, nowMs)
}

func (c *Client) settleGoalChannel(ctx context.Context, store Store, channelID string, nowMs int64) error {
	snapshot, err := c.goalSnapshotWithStore(ctx, store, channelID, nowMs)
	if err != nil {
		return err
	}
	progress, err := store.FindGoalProgress(ctx, channelID)
	if err != nil {
		return err
	}
	var outcomes map[string]GoalOutcome
	var monthlyCursors map[string]string
	var twitchRules []TwitchGoalRule
	if progress != nil {
		outcomes = progress.Outcomes
		monthlyCursors = progress.MonthlyCursors
		twitchRules = progress.TwitchActions
	}
	for _, snapshotGoal := range snapshot.Goals {
		goal := snapshotGoal.Goal
		if goal.Mode == GoalModeMonthly {
			currentPeriod, err := GoalMonthAt(nowMs, goal.TimeZone)
			if err != nil {
				return err
			}
			storedCursor, hasStoredCursor := monthlyCursors[goal.ID]
			cursor := storedCursor
			if !hasStoredCursor {
				createdPeriod, err := GoalMonthAt(goal.CreatedAt, goal.TimeZone)
				if err != nil {
					return err
				}
				cursor = createdPeriod.Key
			}
			cursorPath := "monthlyCursors." + goal.ID
			var cursorCondition any = bson.M{"$exists": false}
			if hasStoredCursor && storedCursor != "" {
				cursorCondition = storedCursor
			}
			if cursor < currentPeriod.Key {
				period, err := GoalMonthForKey(cursor, goal.TimeZone)
				if err != nil {
					return err
				}
				next, err := NextGoalMonth(cursor, goal.TimeZone)
				if err != nil {
					return err
				}
				path := "outcomes." + monthlyOutcomeKey(goal.ID, cursor)
				_, previousOutcome := outcomes[monthlyOutcomeKey(goal.ID, cursor)]
				if previousOutcome {
					if _, err := store.UpdateGoalSet(ctx, bson.M{
						"_id":      channelID,
						"revision": float64(snapshot.Revision),
						"goals.id": goal.ID,
						cursorPath: cursorCondition,
					}, bson.M{"$set": bson.M{cursorPath: next.Key}}); err != nil {
						return err
					}
				} else {
					total, err := c.goalContributionTotalWithStore(ctx, store, channelID, goal, nowMs, &period)
					if err != nil {
						return err
					}
					phase := GoalPhaseFailed
					if total >= goal.Target {
						phase = GoalPhaseCompleted
					}
					var selected *GoalAction
					if goal.Actions != nil {
						if phase == GoalPhaseCompleted {
							selected = goal.Actions.Completion
						} else {
							selected = goal.Actions.Failure
						}
					}
					suppressed := selected != nil && next.Key < currentPeriod.Key
					var action *GoalAction
					if !suppressed {
						action = selected
					}
					outcome := GoalOutcome{
						Phase:        phase,
						Sequence:     1,
						At:           nowMs,
						ActionStatus: GoalActionNone,
					}
					if action != nil {
						outcome.ActionStatus = GoalActionRunning
					}
					if suppressed {
						outcome.ActionSuppressed = GoalSuppressedHistoricalCatchup
					}
					claimed, err := store.UpdateGoalSet(ctx, bson.M{
						"_id":              channelID,
						"revision":         float64(snapshot.Revision),
						"goals.id":         goal.ID,
						cursorPath:         cursorCondition,
						path + ".sequence": bson.M{"$exists": false},
					}, bson.M{"$set": bson.M{
						path:       encodeGoalOutcome(outcome),
						cursorPath: next.Key,
					}})
					if err != nil {
						return err
					}
					if claimed && action != nil {
						if err := c.finishGoalAction(ctx, store, channelID, goal.ID, path, outcome, *action); err != nil {
							return err
						}
					}
				}
			}
			// A current-month completion is independent of the catch-up cursor.
			if (snapshotGoal.Outcome != nil && snapshotGoal.Outcome.ActionStatus == GoalActionRunning) ||
				snapshotGoal.Current < goal.Target || snapshotGoal.Outcome != nil {
				continue
			}
			path := "outcomes." + monthlyOutcomeKey(goal.ID, currentPeriod.Key)
			var action *GoalAction
			if goal.Actions != nil {
				action = goal.Actions.Completion
			}
			outcome := GoalOutcome{
				Phase:        GoalPhaseCompleted,
				Sequence:     1,
				At:           nowMs,
				ActionStatus: GoalActionNone,
			}
			if action != nil {
				outcome.ActionStatus = GoalActionRunning
			}
			claimed, err := store.UpdateGoalSet(ctx, bson.M{
				"_id":              channelID,
				"revision":         float64(snapshot.Revision),
				"goals.id":         goal.ID,
				path + ".sequence": bson.M{"$exists": false},
			}, bson.M{"$set": bson.M{path: encodeGoalOutcome(outcome)}})
			if err != nil {
				return err
			}
			if claimed && action != nil {
				if err := c.finishGoalAction(ctx, store, channelID, goal.ID, path, outcome, *action); err != nil {
					return err
				}
			}
			continue
		}
		// Wait for the previous attempt before another rolling transition. A
		// stale attempt has an unknown result and is never retried.
		if snapshotGoal.Outcome != nil && snapshotGoal.Outcome.ActionStatus == GoalActionRunning {
			continue
		}
		phase := NextGoalOutcome(goal, snapshotGoal.Current, snapshotGoal.Outcome, nowMs)
		if phase == nil {
			continue
		}
		var action *GoalAction
		if goal.Actions != nil {
			if *phase == GoalPhaseCompleted {
				action = goal.Actions.Completion
			} else {
				action = goal.Actions.Failure
			}
		}
		sequence := int64(1)
		var previousSequence any = bson.M{"$exists": false}
		if snapshotGoal.Outcome != nil {
			sequence = snapshotGoal.Outcome.Sequence + 1
			previousSequence = float64(snapshotGoal.Outcome.Sequence)
		}
		outcome := GoalOutcome{
			Phase:        *phase,
			Sequence:     sequence,
			At:           nowMs,
			ActionStatus: GoalActionNone,
		}
		if action != nil {
			outcome.ActionStatus = GoalActionRunning
		}
		path := "outcomes." + goal.ID
		claimed, err := store.UpdateGoalSet(ctx, bson.M{
			"_id":              channelID,
			"revision":         float64(snapshot.Revision),
			"goals.id":         goal.ID,
			path + ".sequence": previousSequence,
		}, bson.M{"$set": bson.M{path: encodeGoalOutcome(outcome)}})
		if err != nil {
			return err
		}
		if claimed && action != nil {
			if err := c.finishGoalAction(ctx, store, channelID, goal.ID, path, outcome, *action); err != nil {
				return err
			}
		}
	}
	if err := c.settleTwitchGoals(ctx, store, channelID, snapshot.Revision, snapshot.Plan, twitchRules, outcomes, nowMs); err != nil {
		return err
	}
	return nil
}

func (c *Client) settleTwitchGoals(
	ctx context.Context,
	store Store,
	channelID string,
	revision int64,
	plan GoalPlan,
	rules []TwitchGoalRule,
	outcomes map[string]GoalOutcome,
	nowMs int64,
) error {
	if len(rules) == 0 {
		return nil
	}
	document, err := store.ReadTwitchState(ctx, channelID+":twitchgoals")
	if err != nil {
		return err
	}
	var stored *StoredTwitchGoals
	if document != nil {
		stored = document.State
	}
	known := make(map[string]bool)
	if stored != nil {
		for _, goal := range stored.Goals {
			known[twitchOutcomeKey(goal.ID)] = true
		}
	}
	oldKeys := make([]string, 0)
	for key, outcome := range outcomes {
		if strings.HasPrefix(key, "twitch:") && !known[key] && nowMs-outcome.At > twitchOutcomeKeepMs {
			oldKeys = append(oldKeys, key)
		}
	}
	if len(oldKeys) > 0 {
		unset := bson.M{}
		for _, key := range oldKeys {
			unset["outcomes."+key] = 1
		}
		if _, err := store.UpdateGoalSet(ctx, bson.M{"_id": channelID}, bson.M{"$unset": unset}); err != nil {
			return err
		}
	}
	if stored == nil {
		return nil
	}
	for _, goal := range stored.Goals {
		var rule *TwitchGoalRule
		for i := range rules {
			if rules[i].Type == goal.Type {
				rule = &rules[i]
				break
			}
		}
		key := twitchOutcomeKey(goal.ID)
		if _, exists := outcomes[key]; exists || rule == nil {
			continue
		}
		var phase *GoalOutcomePhase
		if optionalTruthy(goal.ReachedAt) {
			value := GoalPhaseCompleted
			phase = &value
		} else if goal.Phase == TwitchGoalPhaseEnded && goal.Achieved != nil && !*goal.Achieved && !optionalTruthy(goal.AboveSeenAt) {
			value := GoalPhaseFailed
			phase = &value
		}
		if phase == nil {
			continue
		}
		var action *TwitchGoalAction
		if *phase == GoalPhaseCompleted {
			action = rule.Completion
		} else {
			action = rule.Failure
		}
		if action == nil {
			continue
		}
		var atText string
		if *phase == GoalPhaseCompleted {
			if goal.ReachedAt != nil {
				atText = *goal.ReachedAt
			}
		} else if goal.EndedAt != nil {
			atText = *goal.EndedAt
		}
		atMs, ok := wire.ParseJSTimeMs(atText)
		if !ok || atMs < action.ArmedAt {
			continue
		}
		var suppressed GoalSuppressed
		if *phase == GoalPhaseCompleted && goal.ReachedBy != "event" {
			suppressed = GoalSuppressedNotSeen
		} else if nowMs-atMs > twitchActionMaxAgeMs {
			suppressed = GoalSuppressedHistoricalCatchup
		} else if plan == GoalPlanFree && IsPremiumTwitchGoalType(goal.Type) {
			suppressed = GoalSuppressedPlan
		}
		outcome := GoalOutcome{
			Phase:        *phase,
			Sequence:     1,
			At:           nowMs,
			ActionStatus: GoalActionRunning,
		}
		if suppressed != "" {
			outcome.ActionStatus = GoalActionNone
			outcome.ActionSuppressed = suppressed
		}
		path := "outcomes." + key
		claimed, err := store.UpdateGoalSet(ctx, bson.M{
			"_id":              channelID,
			"revision":         float64(revision),
			path + ".sequence": bson.M{"$exists": false},
		}, bson.M{"$set": bson.M{path: encodeGoalOutcome(outcome)}})
		if err != nil {
			return err
		}
		if claimed && suppressed == "" {
			if err := c.finishGoalAction(ctx, store, channelID, "twitch-"+string(goal.Type), path, outcome,
				GoalAction{Type: action.Type, Text: action.Text}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Client) finishGoalAction(
	ctx context.Context,
	store Store,
	channelID, goalID, path string,
	outcome GoalOutcome,
	action GoalAction,
) error {
	actionStatus := GoalActionFinished
	if err := c.runGoalAction(ctx, store, channelID, action, goalID); err != nil {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		actionStatus = GoalActionError
		c.logError(ctx, "goals", "Goal action failed", map[string]any{
			"channel":  channelID,
			"goal":     goalID,
			"sequence": outcome.Sequence,
		})
	}
	_, err := store.UpdateGoalSet(ctx, bson.M{
		"_id":                  channelID,
		path + ".sequence":     float64(outcome.Sequence),
		path + ".actionStatus": "running",
	}, bson.M{"$set": bson.M{path + ".actionStatus": string(actionStatus)}})
	return err
}

func (c *Client) runGoalAction(ctx context.Context, store Store, channelID string, action GoalAction, goalID string) error {
	if c.actionExecutor == nil {
		return errors.New("goals: goal action executor is not configured")
	}
	if action.Type == GoalActionMessage {
		return c.actionExecutor.ExecuteMessageAction(ctx, channelID, action.Text)
	}
	plan, err := c.goalPlanWithStore(ctx, store, channelID)
	if err != nil {
		return err
	}
	return c.actionExecutor.ExecuteASTAction(ctx, channelID, goalID, action.Text, plan)
}
