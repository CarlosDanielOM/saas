package functions

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/domain"
	goalsint "dimacron/internal/goals"
	"dimacron/internal/platform"
)

var (
	communityGoalItemKeyPattern  = regexp.MustCompile(`^[a-z0-9_]{1,48}$`)
	communityGoalQuantityPattern = regexp.MustCompile(`^[1-9][0-9]*$`)
)

const communityGoalMaxQuantity int64 = 1_000_000_000

// communityRequiredGoalContributionError mirrors the baseline exception thrown
// when a durable Twitch event action could not journal its goal contribution.
type communityRequiredGoalContributionError struct{}

func (e *communityRequiredGoalContributionError) Error() string {
	return "Required goal contribution could not be journaled"
}

func communityGoalAddHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "Error: goal_permission_required", nil
	}
	c := call.Context
	if (c.Authorization != nil && c.Authorization.Origin == "llm") || c.Platform != "twitch" {
		return "Error: goal_permission_required", nil
	}

	itemKey := ValueString(Arg(args, 0))
	rawQuantity := ValueString(Arg(args, 1))
	if !communityGoalItemKeyPattern.MatchString(itemKey) || !communityGoalQuantityPattern.MatchString(rawQuantity) {
		return "Error: invalid_goal_contribution", nil
	}
	parsedQuantity, parseErr := strconv.ParseUint(rawQuantity, 10, 64)
	if parseErr != nil || parsedQuantity > uint64(communityGoalMaxQuantity) || len(args) > 3 {
		return "Error: invalid_goal_contribution", nil
	}
	quantity := int64(parsedQuantity)

	receipt := ""
	if len(args) == 3 {
		receipt = strings.TrimSpace(ValueString(Arg(args, 2)))
		if receipt == "" || communityRuneLen(receipt) > 200 {
			return "Error: invalid_goal_receipt", nil
		}
	}

	identity, hasIdentity := ast.NextGoalContribution(c.EffectContext, c.BroadcasterID)
	var receiptIdentity string
	var occurredAt time.Time
	if hasIdentity && identity != nil {
		authorizedChat := identity.Origin.Kind == "chat-command" && identity.Actor.Chat != nil &&
			(identity.Actor.UserID == c.BroadcasterID || communityGoalHasModeratorBadge(identity.Actor.Chat.Badges))
		authorizedEvent := identity.Origin.Kind == "twitch-event" && identity.EventsubConfig &&
			c.Authorization != nil && c.Authorization.Origin == "authored"
		if !authorizedChat && !authorizedEvent {
			return "Error: goal_permission_required", nil
		}
		if receipt != "" {
			receiptIdentity = communityJSONStringify([]any{"explicit", identity.ActionKey, receipt})
		} else {
			receiptIdentity = communityJSONStringify([]any{"origin", identity.Origin.Kind, identity.Origin.ID, identity.ActionKey})
		}
		occurredAt, _ = communityParseDate(identity.Origin.OccurredAt)
	} else {
		hasIdentity = false
		identity = nil
		if c.Authorization == nil || c.Authorization.Origin != "chat" ||
			c.Authorization.Identity == nil || c.Authorization.Identity.Level < 7 {
			return "Error: goal_permission_required", nil
		}
		if receipt == "" {
			return "Error: goal_receipt_required", nil
		}
		if c.ScopeType == "" || c.ScopeName == "" {
			return "Error: goal_scope_required", nil
		}
		receiptIdentity = communityJSONStringify([]any{"explicit", c.ScopeType, c.ScopeName, c.CommandID, receipt})
		occurredAt = platform.Now(call.Env)
	}

	ingestErr := communityGoalIngestCustomContribution(ctx, call.Env, c.BroadcasterID, receiptIdentity, itemKey, quantity, occurredAt)
	if ingestErr == nil {
		return "", nil
	}
	var contractErr *domain.ContractError
	if goalsint.IsGoalError(ingestErr) || errors.As(ingestErr, &contractErr) {
		return "Error: goal_contribution_failed", nil
	}
	if hasIdentity && identity != nil && identity.Origin.Kind == "twitch-event" && identity.EventsubConfig {
		return nil, &communityRequiredGoalContributionError{}
	}
	return "Error: goal_contribution_failed", nil
}

func communityGoalHasModeratorBadge(badges []ast.EffectBadge) bool {
	for _, badge := range badges {
		if badge.SetID == "moderator" || badge.SetID == "lead_moderator" {
			return true
		}
	}
	return false
}

func communityRegisterGoals(r *ast.Registry, _ Adapters) error {
	return r.Register("goal.add", communityGoalAddHandler, ast.FunctionMeta{
		Description:  "Record an item on a configured currency goal. This does not charge a customer or verify a sale.",
		Syntax:       "goal.add item_name quantity [receipt_id]",
		Category:     "goals",
		MinUserLevel: 7,
		Surfaces:     []string{"authoring"},
		Examples:     []string{"goal.add sticker 3"},
		Keywords:     []string{"goal", "currency", "contribution", "meta"},
	})
}
