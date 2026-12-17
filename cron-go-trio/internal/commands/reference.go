package commands

import (
	"context"
	"errors"
	"math"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func refused(code, message string) (ast.ReferenceResult, error) {
	return ast.ReferenceResult{Error: true, Type: code, Message: message}, nil
}

// ExecuteReference gates the real caller before evaluating a stored,
// streamer-authored body. Nested references stay deferred until delivery.
func (c *Client) ExecuteReference(ctx context.Context, req ast.CommandReferenceRequest) (ast.ReferenceResult, error) {
	channel, name := req.ChannelID, req.CommandName
	row, err := c.repo.lookup(ctx, channel, name)
	if err != nil {
		if ctx.Err() != nil {
			return ast.ReferenceResult{}, ctx.Err()
		}
		if c.env.Log != nil {
			c.env.Log.Warn("Error retrieving command", nil)
		}
		return refused("command_not_found", "Error retrieving command")
	}
	if row == nil {
		return refused("command_not_found", "Command does not exist")
	}
	if !doc.Bool(row, "enabled") {
		return refused("command_disabled", "Command is disabled")
	}
	auth := req.Authorization
	if !allowed(auth.Origin, auth.Identity, row["permissionExpression"], row["userLevel"]) {
		return refused("permission_denied", "You do not have permission to use this command")
	}
	executionName := ast.Lower(name)
	seconds := doc.Number(row, "cooldown")
	if doc.IsFinite(seconds) && seconds > 0 {
		ms := math.Ceil(seconds * 1000)
		if ms > float64(math.MaxInt64/int64(time.Millisecond)) {
			return ast.ReferenceResult{}, errors.New("invalid command cooldown")
		}
		acquired, err := c.repo.cooldown(ctx, channel, executionName, time.Duration(ms)*time.Millisecond)
		if err != nil {
			return ast.ReferenceResult{}, errors.New("command cooldown unavailable")
		}
		if !acquired {
			return refused("command_cooldown", "Command is on cooldown")
		}
	}
	path := req.State
	if path.VisitedCommands == nil {
		path.VisitedCommands = map[string]bool{channel + ":" + executionName: true}
	}
	if path.Budget == nil {
		path.Budget = ast.NewRefBudget(ast.DefaultReferenceBudget)
	}
	scope := doc.String(row, "cmd")
	if scope == "" {
		scope = name
	}
	sc := ast.SpecialContext{
		ChannelID: channel, EventData: req.EventData, Argument: req.Argument, LiteralArguments: true,
		ScopeType: "command", ScopeName: scope, Count: doc.Float(row, "count"), UserLevel: ast.Level(ast.LevelBroadcaster),
		ReferenceState: &path,
	}
	if alias := doc.String(row, "name"); alias != "" {
		sc.ScopeAliases = []string{alias}
	}
	if auth.Origin != "llm" && req.Effect != nil {
		id := doc.String(row, "_id")
		if oid, ok := row["_id"].(bson.ObjectID); ok {
			id = oid.Hex()
		}
		if id == "" {
			id = executionName
		}
		sc.Effect = req.Effect.Scope(channel, "command:"+id)
	}
	result, err := c.RenderSpecial(ctx, doc.String(row, "message"), sc)
	if err != nil {
		// Delivery records the message in the activity log. Avoid exposing
		// a raw provider error from an AST handler.
		if ctx.Err() != nil {
			return ast.ReferenceResult{}, ctx.Err()
		}
		if errors.Is(err, ast.ErrRequiredGoalContribution) {
			return ast.ReferenceResult{}, ast.ErrRequiredGoalContribution
		}
		return ast.ReferenceResult{}, errors.New("command render failed")
	}
	if result.CountModified {
		// Commands.updateCommandInDB reports errors without rejecting the
		// already-rendered response. Never replay effects after a failed save.
		if err := c.repo.count(ctx, channel, name, result.Count); err != nil && c.env.Log != nil {
			c.env.Log.Warn("Error updating command count", nil)
		}
	}
	return ast.ReferenceResult{Type: "success", Message: result.ParsedText, References: result.References}, nil
}
