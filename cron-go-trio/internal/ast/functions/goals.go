package functions

import (
	"context"
	"errors"
	"regexp"
	"strconv"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/goals"
)

var (
	goalItem     = regexp.MustCompile("^[a-z0-9_]{1,48}$")
	goalQuantity = regexp.MustCompile("^[1-9][0-9]{0,9}$")
)

func registerGoals(r *ast.Registry, d Deps) error {
	journal := goals.NewJournal(d.Env)
	return r.Register("goal.add", goalAdd(d.Env, journal.Add), &ast.Metadata{
		Description: "Record an item on a configured currency goal. This does not charge a customer or verify a sale.",
		Syntax:      "goal.add item_name quantity [receipt_id]", Category: "goals", MinUserLevel: 7,
		Surfaces: []ast.Surface{ast.SurfaceAuthoring}, Examples: []string{"goal.add sticker 3"},
		Keywords: []string{"goal", "currency", "contribution", "meta"},
	})
}

func goalChatAllowed(id ast.EffectAction, channel string) bool {
	if id.Origin.Kind != ast.OriginChatCommand || id.Actor.Chat == nil {
		return false
	}
	if id.Actor.UserID == channel {
		return true
	}
	for _, badge := range id.Actor.Chat.Badges {
		if badge.SetID == "moderator" || badge.SetID == "lead_moderator" {
			return true
		}
	}
	return false
}

func goalAdd(env *core.Env, add func(context.Context, goals.Contribution) error) ast.Handler {
	return func(c *ast.Call) (ast.Value, error) {
		const denied = "Error: goal_permission_required"
		ec := c.Exec
		auth := ec.Authorization
		if ec.Platform != "twitch" || auth != nil && auth.Origin == "llm" {
			return denied, nil
		}
		item, raw := c.Arg(0), c.Arg(1)
		if len(c.Args) > 3 || !goalItem.MatchString(item) || !goalQuantity.MatchString(raw) {
			return "Error: invalid_goal_contribution", nil
		}
		quantity, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || quantity > 1e9 {
			return "Error: invalid_goal_contribution", nil
		}
		receipt := doc.TrimSpace(c.Arg(2))
		if len(c.Args) == 3 && (receipt == "" || doc.RuneCount(receipt) > 200) {
			return "Error: invalid_goal_receipt", nil
		}
		contribution := goals.Contribution{Channel: ec.BroadcasterID, Item: item, Quantity: quantity}
		id, verified := ec.Effect.NextGoalContribution(ec.BroadcasterID)
		required := verified && id.Origin.Kind == ast.OriginTwitchEvent && id.EventsubConfig
		var parts []string
		if verified {
			// Only signed ingress carries the actor. Event data and authored levels
			// may be set by the command body and cannot convey moderator authority.
			if !goalChatAllowed(id, ec.BroadcasterID) && !(required && auth != nil && auth.Origin == "authored") {
				return denied, nil
			}
			if receipt != "" {
				parts = []string{"explicit", id.ActionKey, receipt}
			} else {
				parts = []string{"origin", id.Origin.Kind, id.Origin.ID, id.ActionKey}
			}
			contribution.OccurredAt = doc.Time(id.Origin.OccurredAt)
		} else {
			if auth == nil || auth.Origin != "chat" || auth.Identity == nil || !(auth.Identity.Level >= 7) {
				return denied, nil
			}
			if receipt == "" {
				return "Error: goal_receipt_required", nil
			}
			if ec.ScopeType == "" || ec.ScopeName == "" {
				return "Error: goal_scope_required", nil
			}
			parts = []string{"explicit", ec.ScopeType, ec.ScopeName, ec.CommandID, receipt}
			contribution.OccurredAt = doc.JSTime(env.Clock.Now())
		}
		contribution.Identity, _ = doc.MarshalString(parts)
		if err := add(c.Ctx, contribution); err != nil {
			if required && !errors.Is(err, goals.ErrConflict) && !errors.Is(err, goals.ErrInvalidContribution) {
				return nil, ast.ErrRequiredGoalContribution
			}
			return "Error: goal_contribution_failed", nil
		}
		return "", nil
	}
}
