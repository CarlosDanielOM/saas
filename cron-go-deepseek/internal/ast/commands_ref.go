package ast

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/ast/state"
	"dimacron/internal/platform"
)

// CommandDocument is the subset of a stored custom command used by AST
// command references. Raw retains every field for cache round-trips.
type CommandDocument struct {
	ID                   string
	Name                 string
	Cmd                  string
	Message              string
	Type                 string
	Activation           string
	Enabled              bool
	Cooldown             float64
	CooldownOverride     bool
	Count                int
	UserLevel            any
	PermissionExpression any
	Raw                  map[string]any
}

// CommandStore is the persistence boundary used by the default reference
// executor. DefaultPlatformCommandStore implements the baseline Redis/Mongo
// behavior; tests inject fakes.
type CommandStore interface {
	LoadCommand(ctx context.Context, channelID, command string) (*CommandDocument, *CommandBodyResult, error)
	AcquireCooldown(ctx context.Context, key string, duration time.Duration) (bool, error)
	KeywordState(ctx context.Context, channelID, id string) (enabled bool, count int, found bool, err error)
	SaveKeywordCount(ctx context.Context, channelID, id string, count int) error
	SaveCommandCount(ctx context.Context, channelID, command string, count int) error
}

// CommandBodyResult is the rendered result of executing one referenced
// command body (before recursive delivery).
type CommandBodyResult struct {
	Error             bool
	Message           string
	Type              string
	Status            int
	CommandReferences []CommandRef
	Count             int
	CountModified     bool
}

// CommandReferenceExecutor executes one deferred #(name ...) request.
type CommandReferenceExecutor interface {
	ExecuteReference(ctx context.Context, request CommandRef) (CommandBodyResult, error)
}

// CommandRenderInput is the rendered command body request passed from a
// reference executor back into the Engine.
type CommandRenderInput struct {
	ChannelID     string
	Command       *CommandDocument
	Request       CommandRef
	ExecutionName string
	EffectContext *EffectContext
}

// CommandRenderResult is the pure parse/render outcome of a command body.
type CommandRenderResult struct {
	ParsedText        string
	CommandReferences []CommandRef
	Count             int
	CountModified     bool
}

// CommandRenderer renders a stored command body into text and refs.
type CommandRenderer interface {
	RenderCommand(ctx context.Context, input CommandRenderInput) (CommandRenderResult, error)
}

// DefaultPlatformCommandStore is the real Redis/Mongo command store.
type DefaultPlatformCommandStore struct {
	Env *platform.Env
}

func commandDocumentFromMap(document map[string]any) *CommandDocument {
	doc := &CommandDocument{Raw: document}
	if value, ok := document["_id"]; ok && value != nil {
		doc.ID = jsString(value)
	}
	if value, ok := document["name"]; ok && value != nil {
		doc.Name = jsString(value)
	}
	if value, ok := document["cmd"]; ok && value != nil {
		doc.Cmd = jsString(value)
	}
	if value, ok := document["message"]; ok && value != nil {
		doc.Message = jsString(value)
	}
	if value, ok := document["type"]; ok && value != nil {
		doc.Type = jsString(value)
	}
	if value, ok := document["activation"]; ok && value != nil {
		doc.Activation = jsString(value)
	}
	if value, ok := document["enabled"].(bool); ok {
		doc.Enabled = value
	}
	if value, ok := document["cooldown"]; ok && value != nil {
		if number, ok := numberValue(value); ok {
			doc.Cooldown = number
		} else {
			number, _ := jsNumber(value)
			doc.Cooldown = number
		}
	}
	if value, ok := document["cooldownOverride"].(bool); ok {
		doc.CooldownOverride = value
	}
	if value, ok := document["count"]; ok && value != nil {
		if number, ok := numberValue(value); ok {
			doc.Count = int(math.Trunc(number))
		}
	}
	if value, ok := document["userLevel"]; ok {
		doc.UserLevel = value
	}
	if value, ok := document["permissionExpression"]; ok {
		doc.PermissionExpression = value
	}
	return doc
}

func normalizeBSONValue(value any) any {
	switch v := value.(type) {
	case nil:
		return nil
	case bson.ObjectID:
		return v.Hex()
	case bson.DateTime:
		return v.Time().UTC().Format("2006-01-02T15:04:05.000Z")
	case bson.A:
		out := make([]any, len(v))
		for i := range v {
			out[i] = normalizeBSONValue(v[i])
		}
		return out
	case bson.M:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = normalizeBSONValue(item)
		}
		return out
	case bson.D:
		out := make(map[string]any, len(v))
		for _, item := range v {
			out[item.Key] = normalizeBSONValue(item.Value)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = normalizeBSONValue(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = normalizeBSONValue(v[i])
		}
		return out
	case int32:
		return int(v)
	case int64:
		return v
	default:
		return value
	}
}

func isRedisNil(err error) bool {
	if err == nil {
		return false
	}
	return err.Error() == "redis: nil"
}

func (s *DefaultPlatformCommandStore) LoadCommand(ctx context.Context, channelID, command string) (*CommandDocument, *CommandBodyResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	cacheKey := channelID + ":commands:" + command
	if s.Env != nil && s.Env.Cache != nil {
		client, err := s.Env.Cache.Client(ctx, "Commands")
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			return nil, &CommandBodyResult{Error: true, Message: "Error retrieving command", Status: 500, Type: "command_not_found"}, nil
		}
		if client != nil {
			cached, err := client.Get(ctx, cacheKey).Result()
			if err == nil && cached != "" {
				var parsed map[string]any
				if jsonErr := json.Unmarshal([]byte(cached), &parsed); jsonErr != nil {
					return nil, &CommandBodyResult{Error: true, Message: "Error retrieving command", Status: 500, Type: "command_not_found"}, nil
				}
				return commandDocumentFromMap(normalizeBSONValue(parsed).(map[string]any)), nil, nil
			}
			if err != nil && !isRedisNil(err) {
				if ctx.Err() != nil {
					return nil, nil, ctx.Err()
				}
				return nil, &CommandBodyResult{Error: true, Message: "Error retrieving command", Status: 500, Type: "command_not_found"}, nil
			}
		}
	}
	if s.Env == nil || s.Env.Mongo == nil {
		return nil, &CommandBodyResult{Error: true, Message: "Error retrieving command", Status: 500, Type: "command_not_found"}, nil
	}
	database, err := s.Env.Mongo.Database(ctx, "Commands")
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, &CommandBodyResult{Error: true, Message: "Error retrieving command", Status: 500, Type: "command_not_found"}, nil
	}
	filter := map[string]any{
		"channelID":  channelID,
		"activation": map[string]any{"$ne": "keyword"},
		"cmd":        command,
	}
	var raw bson.M
	err = database.Collection("commands").FindOne(ctx, filter).Decode(&raw)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if err.Error() == "mongo: no documents in result" {
			return nil, &CommandBodyResult{Error: true, Message: "Command does not exist", Status: 400, Type: "command_not_found"}, nil
		}
		return nil, &CommandBodyResult{Error: true, Message: "Error retrieving command", Status: 500, Type: "command_not_found"}, nil
	}
	normalized := normalizeBSONValue(raw).(map[string]any)
	doc := commandDocumentFromMap(normalized)
	if s.Env.Cache != nil {
		client, err := s.Env.Cache.Client(ctx, "Commands")
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			return nil, &CommandBodyResult{Error: true, Message: "Error retrieving command", Status: 500, Type: "command_not_found"}, nil
		}
		payload := jsStringify(normalized)
		if client != nil {
			if err := client.Set(ctx, cacheKey, payload, time.Hour).Err(); err != nil {
				if ctx.Err() != nil {
					return nil, nil, ctx.Err()
				}
				return nil, &CommandBodyResult{Error: true, Message: "Error retrieving command", Status: 500, Type: "command_not_found"}, nil
			}
		}
	}
	return doc, nil, nil
}

func (s *DefaultPlatformCommandStore) AcquireCooldown(ctx context.Context, key string, duration time.Duration) (bool, error) {
	if s.Env == nil || s.Env.Cache == nil {
		return false, errors.New("ast: cache unavailable for command cooldown")
	}
	client, err := s.Env.Cache.Client(ctx, "CommandCooldown")
	if err != nil {
		return false, err
	}
	if client == nil {
		return false, errors.New("ast: cache client unavailable for command cooldown")
	}
	return client.SetNX(ctx, key, "1", duration).Result()
}

func (s *DefaultPlatformCommandStore) KeywordState(ctx context.Context, channelID, id string) (bool, int, bool, error) {
	if s.Env == nil || s.Env.Mongo == nil {
		return false, 0, false, errors.New("ast: mongo unavailable for keyword command")
	}
	database, err := s.Env.Mongo.Database(ctx, "Commands")
	if err != nil {
		return false, 0, false, err
	}
	filter := map[string]any{"channelID": channelID, "activation": "keyword"}
	if objectID, err := bson.ObjectIDFromHex(id); err == nil {
		filter["_id"] = objectID
	} else {
		filter["_id"] = id
	}
	var raw bson.M
	if err := database.Collection("commands").FindOne(ctx, filter).Decode(&raw); err != nil {
		if err.Error() == "mongo: no documents in result" {
			return false, 0, false, nil
		}
		return false, 0, false, err
	}
	normalized := normalizeBSONValue(raw).(map[string]any)
	enabled, _ := normalized["enabled"].(bool)
	count := 0
	if number, ok := numberValue(normalized["count"]); ok {
		count = int(math.Trunc(number))
	}
	return enabled, count, true, nil
}

func (s *DefaultPlatformCommandStore) SaveKeywordCount(ctx context.Context, channelID, id string, count int) error {
	if s.Env == nil || s.Env.Mongo == nil {
		return errors.New("ast: mongo unavailable for keyword count")
	}
	database, err := s.Env.Mongo.Database(ctx, "Commands")
	if err != nil {
		return err
	}
	filter := map[string]any{"channelID": channelID, "activation": "keyword"}
	if objectID, err := bson.ObjectIDFromHex(id); err == nil {
		filter["_id"] = objectID
	} else {
		filter["_id"] = id
	}
	if _, err := database.Collection("commands").UpdateOne(ctx, filter, map[string]any{"$set": map[string]any{"count": count}}); err != nil {
		return err
	}
	if s.Env.Cache != nil {
		client, err := s.Env.Cache.Client(ctx, "Keywords")
		if err != nil {
			return err
		}
		if err := client.Del(ctx, "keywords:body:"+channelID+":"+id).Err(); err != nil {
			return err
		}
	}
	return nil
}

func (s *DefaultPlatformCommandStore) SaveCommandCount(ctx context.Context, channelID, command string, count int) error {
	if s.Env == nil || s.Env.Mongo == nil {
		return errors.New("ast: mongo unavailable for command count")
	}
	database, err := s.Env.Mongo.Database(ctx, "Commands")
	if err != nil {
		return err
	}
	filter := map[string]any{
		"channelID":  channelID,
		"activation": map[string]any{"$ne": "keyword"},
		"cmd":        command,
	}
	if _, err := database.Collection("commands").UpdateOne(ctx, filter, map[string]any{"$set": map[string]any{"count": count}}); err != nil {
		return err
	}
	if s.Env.Cache != nil {
		if client, err := s.Env.Cache.Client(ctx, "Commands"); err == nil {
			_ = client.Del(ctx, channelID+":commands:"+command).Err()
		}
	}
	return nil
}

// DefaultReferenceExecutor implements commands.handler.ts semantics for
// deferred command references: lookup, enabled, authorization, cooldown,
// keyword count refresh, rendering, and count updates.
type DefaultReferenceExecutor struct {
	Env      *platform.Env
	Store    state.Store
	Accounts AccountLookup
	Renderer CommandRenderer
	Commands CommandStore
	Clock    platform.Clock
	Logger   platform.Logger
}

func (e *DefaultReferenceExecutor) commandStore() CommandStore {
	if e.Commands != nil {
		return e.Commands
	}
	return &DefaultPlatformCommandStore{Env: e.Env}
}

func (e *DefaultReferenceExecutor) accountPlan(ctx context.Context, channelID string) Plan {
	if e.Accounts == nil {
		return PlanFree
	}
	info, err := e.Accounts.GetTwitchAccount(ctx, channelID)
	if err != nil || info == nil {
		return PlanFree
	}
	return normalizePlan(info.PlanTier)
}

func minimumCommandCooldown(plan Plan) float64 {
	switch plan {
	case PlanPro:
		return 1
	case PlanPremium:
		return 3
	default:
		return 5
	}
}

func (e *DefaultReferenceExecutor) ExecuteReference(ctx context.Context, request CommandRef) (CommandBodyResult, error) {
	if e.Renderer == nil {
		return CommandBodyResult{}, errors.New("ast: nil command renderer")
	}
	store := e.commandStore()
	doc, lookupFailure, err := store.LoadCommand(ctx, request.ChannelID, request.CommandName)
	if err != nil {
		return CommandBodyResult{}, err
	}
	if lookupFailure != nil {
		return *lookupFailure, nil
	}
	if doc == nil {
		return CommandBodyResult{Error: true, Message: "Command does not exist", Status: 400, Type: "command_not_found"}, nil
	}
	isKeyword := doc.Activation == "keyword"
	executionName := strings.ToLower(request.CommandName)
	if isKeyword {
		executionName = "keyword:" + doc.ID
	}
	if !doc.Enabled {
		return CommandBodyResult{Error: true, Message: "Command is disabled", Status: 400, Type: "command_disabled"}, nil
	}
	if !CommandExecutionAllowed(doc.PermissionExpression, doc.UserLevel, &request.Authorization) {
		return CommandBodyResult{Error: true, Message: "You do not have permission to use this command", Status: 403, Type: "permission_denied"}, nil
	}
	configuredCooldown := doc.Cooldown
	cooldown := configuredCooldown
	if isKeyword && !doc.CooldownOverride {
		configured := 0.0
		if !math.IsNaN(configuredCooldown) && !math.IsInf(configuredCooldown, 0) {
			configured = configuredCooldown
		}
		minimum := minimumCommandCooldown(e.accountPlan(ctx, request.ChannelID))
		cooldown = math.Max(configured, minimum)
	}
	if !math.IsNaN(cooldown) && !math.IsInf(cooldown, 0) && cooldown > 0 {
		key := fmt.Sprintf("command:execution:cooldown:%s:%s", request.ChannelID, executionName)
		delayMs := math.Ceil(cooldown * 1000)
		duration := time.Duration(int64(delayMs)) * time.Millisecond
		acquired, err := store.AcquireCooldown(ctx, key, duration)
		if err != nil {
			return CommandBodyResult{}, err
		}
		if !acquired {
			return CommandBodyResult{Error: true, Message: "Command is on cooldown", Status: 429, Type: "command_cooldown"}, nil
		}
	}
	if isKeyword {
		enabled, count, found, err := store.KeywordState(ctx, request.ChannelID, doc.ID)
		if err != nil {
			return CommandBodyResult{}, err
		}
		if !found || !enabled {
			return CommandBodyResult{Error: true, Message: "Keyword is disabled or deleted", Status: 400, Type: "command_disabled"}, nil
		}
		doc.Count = count
	}
	refState := request.State
	if refState == nil {
		refState = &RefState{
			VisitedCommands:  map[string]struct{}{request.ChannelID + ":" + executionName: {}},
			CommandRefDepth:  0,
			CommandRefBudget: &RefBudget{Remaining: 50},
		}
		request.State = refState
	}
	var effect *EffectContext
	if request.Authorization.Origin != "llm" {
		configID := doc.ID
		if configID == "" {
			configID = executionName
		}
		effect = ScopeEffect(request.EffectContext, request.ChannelID, "command:"+configID)
	}
	rendered, err := e.Renderer.RenderCommand(ctx, CommandRenderInput{
		ChannelID:     request.ChannelID,
		Command:       doc,
		Request:       request,
		ExecutionName: executionName,
		EffectContext: effect,
	})
	if err != nil {
		return CommandBodyResult{}, err
	}
	if rendered.CountModified {
		if isKeyword {
			if err := store.SaveKeywordCount(ctx, request.ChannelID, doc.ID, rendered.Count); err != nil {
				return CommandBodyResult{}, err
			}
		} else {
			// executeCustomCommand ignores the update response for regular
			// commands; a failed count write never fails the reply.
			_ = store.SaveCommandCount(ctx, request.ChannelID, request.CommandName, rendered.Count)
		}
	}
	return CommandBodyResult{
		Error:             false,
		Message:           rendered.ParsedText,
		Status:            200,
		Type:              "success",
		CommandReferences: rendered.CommandReferences,
		Count:             rendered.Count,
		CountModified:     rendered.CountModified,
	}, nil
}
