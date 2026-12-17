package roulette

import (
	"context"
	"errors"
	"math"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
)

// Executor is the narrow AST engine boundary. *ast.Engine implements it.
type Executor interface {
	Execute(ctx context.Context, req ast.Request) (ast.Result, error)
}

// OwnerAccount is the channel account information a winner action needs.
type OwnerAccount struct {
	ID       string
	Name     string
	PlanTier string
}

// OwnerLookup resolves the streamer account for a channel. Errors fall back to
// the baseline null-owner behavior (free plan, empty fallback name).
type OwnerLookup interface {
	GetOwner(ctx context.Context, channelID string) (*OwnerAccount, error)
}

// LogFunc records the winner action failure row.
type LogFunc func(ctx context.Context, level, message string, fields map[string]any)

// ExecuteDeps carries the dependencies of ExecuteWinnerAction.
type ExecuteDeps struct {
	Executor Executor
	Owners   OwnerLookup
}

// ActionDeps carries the dependencies of RunDueActions.
type ActionDeps struct {
	Store    Store
	Executor Executor
	Owners   OwnerLookup
	Clock    Clock
	Log      LogFunc
}

func actionFromMap(action bson.M) WinnerAction {
	var actor *DrawActor
	if rawActor, ok := action["actor"]; ok && rawActor != nil {
		if actorMap := doc.Map(rawActor); actorMap != nil {
			actor = &DrawActor{
				UserID:          doc.String(actorMap, "userId"),
				UserLogin:       doc.String(actorMap, "userLogin"),
				UserDisplayName: doc.String(actorMap, "userDisplayName"),
				Argument:        doc.String(actorMap, "argument"),
			}
		}
	}
	result := WinnerAction{
		DrawID:     doc.String(action, "drawId"),
		RouletteID: doc.String(action, "rouletteId"),
		ItemID:     doc.String(action, "itemId"),
		Label:      doc.String(action, "label"),
		Source:     doc.String(action, "source"),
		DueAt:      doc.Int(action, "dueAt"),
		Status:     ActionStatus(doc.String(action, "status")),
		Actor:      actor,
	}
	if raw, ok := action["startedAt"]; ok && raw != nil {
		value := doc.Int(raw)
		result.StartedAt = &value
	}
	if raw, ok := action["finishedAt"]; ok && raw != nil {
		value := doc.Int(raw)
		result.FinishedAt = &value
	}
	return result
}

// ClaimAction mirrors claimAction(channelId, now): snapshot the first pending
// due action, persist the running claim with a revision CAS before any effect,
// and return null after 20 lost races or when nothing is due.
func ClaimAction(ctx context.Context, store Store, channelID string, nowMs int64) (*WinnerAction, error) {
	if store == nil {
		return nil, errors.New("roulette: store is not configured")
	}
	for attempt := 0; attempt < 20; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		record, err := store.FindChannel(ctx, channelID)
		if err != nil {
			return nil, err
		}
		if record == nil {
			return nil, nil
		}
		actions := record.Actions
		if actions == nil {
			actions = bson.A{}
		}
		selected := -1
		for index, rawAction := range actions {
			action := doc.Map(rawAction)
			if action == nil {
				continue
			}
			status, ok := rawStringAt(action, "status")
			if !ok || status != string(ActionPending) {
				continue
			}
			dueRaw, hasDue := action["dueAt"]
			if !hasDue {
				continue
			}
			due, valid := jsToNumber(dueRaw)
			if !valid || math.IsNaN(due) || due > float64(nowMs) {
				continue
			}
			selected = index
			break
		}
		if selected < 0 {
			return nil, nil
		}
		claimed := mutableArrayDocument(actions, selected)
		if claimed == nil {
			continue
		}
		claimed["status"] = string(ActionRunning)
		claimed["startedAt"] = jsNumberBSON(float64(nowMs))
		actions[selected] = claimed
		saved, err := store.UpdateClaimed(ctx, channelID, record.Revision, actions, actionDueRaw(actions))
		if err != nil {
			return nil, err
		}
		if !saved {
			continue
		}
		result := actionFromMap(claimed)
		return &result, nil
	}
	return nil, nil
}

// ExecuteWinnerAction mirrors executeWinnerAction(channelId, job): resolve the
// frozen actor/streamer, execute the frozen winner AST with the roulette scope
// and variables, deliver it, and fail when delivery reports an error.
func ExecuteWinnerAction(ctx context.Context, deps ExecuteDeps, channelID string, job WinnerAction) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deps.Executor == nil {
		return errors.New("roulette: AST executor is not configured")
	}
	var owner *OwnerAccount
	if deps.Owners != nil {
		found, err := deps.Owners.GetOwner(ctx, channelID)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// TwitchStreamers.getTwitchAccountById catches lookup errors and
			// resolves null; the action still runs with the free fallback.
			owner = nil
		} else {
			owner = found
		}
	}
	ownerName := ""
	plan := ast.PlanFree
	if owner != nil {
		ownerName = owner.Name
		if owner.PlanTier != "" {
			plan = ast.Plan(owner.PlanTier)
		}
	}
	actor := DrawActor{
		UserID:          channelID,
		UserLogin:       ownerName,
		UserDisplayName: ownerName,
	}
	if job.Actor != nil && job.Actor.UserID != "" {
		actor = *job.Actor
	}
	level := ast.BroadcasterUserLevel
	request := ast.Request{
		Mode:             ast.ModeExecute,
		Source:           job.Source,
		LiteralArguments: true,
		Context: ast.ContextSpec{
			Platform:  "twitch",
			ChannelID: channelID,
			ScopeType: "roulette",
			ScopeName: job.RouletteID,
			EventData: map[string]any{
				"chatter_user_id":    actor.UserID,
				"chatter_user_login": actor.UserLogin,
				"chatter_user_name":  actor.UserDisplayName,
			},
			Argument: actor.Argument,
			Variables: map[string]string{
				"roulette_id":      job.RouletteID,
				"roulette_draw_id": job.DrawID,
				"roulette_item_id": job.ItemID,
				"roulette_item":    job.Label,
			},
			UserPlan:  plan,
			UserLevel: &level,
		},
		Delivery: ast.DeliveryOptions{ChatEnabled: true},
	}
	result, err := deps.Executor.Execute(ctx, request)
	if err != nil {
		return err
	}
	if result.Delivery.Error {
		return errors.New("Winner action delivery failed")
	}
	return nil
}

func runActionRow(ctx context.Context, deps ActionDeps, channelID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// Completion/removal must be durable before any side effect.
	if _, err := Snapshot(ctx, deps.Store, deps.Clock, channelID); err != nil {
		return false, err
	}
	job, err := ClaimAction(ctx, deps.Store, channelID, clockNowMillis(deps.Clock))
	if err != nil {
		return false, err
	}
	if job == nil {
		return false, nil
	}
	status := ActionDone
	if err := ExecuteWinnerAction(ctx, ExecuteDeps{Executor: deps.Executor, Owners: deps.Owners}, channelID, *job); err != nil {
		status = ActionFailed
		if deps.Log != nil {
			deps.Log(ctx, "error", "Roulette winner action failed", map[string]any{
				"channelId": channelID,
				"drawId":    job.DrawID,
			})
		}
	}
	if err := deps.Store.FinishAction(ctx, channelID, job.DrawID, string(status), clockNowMillis(deps.Clock)); err != nil {
		return true, err
	}
	return true, nil
}

// RunDueActions mirrors runDueActions(): at most four due channels per pass,
// each snapshot -> CAS claim -> execute -> finish, with bounded parallel rows.
func RunDueActions(ctx context.Context, deps ActionDeps) (int, error) {
	if deps.Store == nil {
		return 0, errors.New("roulette: store is not configured")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	ids, err := deps.Store.FindDueActionChannelIDs(ctx, clockNowMillis(deps.Clock), 4)
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	type rowResult struct {
		claimed bool
		err     error
	}
	results := make(chan rowResult, len(ids))
	for _, rawID := range ids {
		channelID := rawID
		go func() {
			claimed, rowErr := runActionRow(ctx, deps, channelID)
			results <- rowResult{claimed: claimed, err: rowErr}
		}()
	}
	claimedCount := 0
	var firstErr error
	for range ids {
		result := <-results
		if result.claimed {
			claimedCount++
		}
		if result.err != nil && firstErr == nil {
			firstErr = result.err
		}
	}
	return claimedCount, firstErr
}
