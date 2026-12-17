package functions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
	"dimacron/internal/raids"
)

const defenseRequiredModLevel = 7

type defenseManualAttackPayload struct {
	EventID      string `json:"eventID"`
	ChannelID    string `json:"channelID"`
	ChannelLogin string `json:"channelLogin"`
	ChannelName  string `json:"channelName"`
	TriggeredBy  string `json:"triggeredBy"`
	TriggeredAt  int64  `json:"triggeredAt"`
}

type defenseManualAttackEvent struct {
	Type    string                     `json:"type"`
	Payload defenseManualAttackPayload `json:"payload"`
}

type defenseDependencies interface {
	findRaidSession(ctx context.Context, channelID string, atMs int64, now time.Time) (*raids.RaidSession, error)
	requestRaidBans(ctx context.Context, channelID, sessionID, actorID, requestID, userID string, includeFuture bool, origin string) (*raids.RaidRequest, error)
	projectState(ctx context.Context, channelID string, mutation raids.StateMutation) (raids.ProjectStateResult, error)
	enqueueManualAttack(ctx context.Context, eventID, channelID, channelLogin, channelName string, triggeredAt int64) error
	getStatus(ctx context.Context, channelID string) (*raids.FollowDefenseState, error)
	now() time.Time
}

type defenseEnvDependencies struct {
	env *platform.Env
}

func defenseClock(env *platform.Env) platform.Clock {
	if env != nil && env.Clock != nil {
		return env.Clock
	}
	return platform.RealClock{}
}

func (d defenseEnvDependencies) now() time.Time {
	return defenseClock(d.env).Now()
}

func (d defenseEnvDependencies) sessionStore(ctx context.Context) (raids.SessionStore, error) {
	db, err := moderationDatabase(ctx, d.env, "AST parser")
	if err != nil {
		return nil, err
	}
	return raids.NewMongoSessionStore(db), nil
}

func (d defenseEnvDependencies) findRaidSession(ctx context.Context, channelID string, atMs int64, now time.Time) (*raids.RaidSession, error) {
	store, err := d.sessionStore(ctx)
	if err != nil {
		return nil, err
	}
	return raids.FindRaidSessionAt(ctx, store, channelID, atMs, now)
}

func (d defenseEnvDependencies) requestRaidBans(ctx context.Context, channelID, sessionID, actorID, requestID, userID string, includeFuture bool, origin string) (*raids.RaidRequest, error) {
	store, err := d.sessionStore(ctx)
	if err != nil {
		return nil, err
	}
	client, err := moderationCacheClient(ctx, d.env, "requestRaidBans")
	if err != nil {
		return nil, err
	}
	clock := defenseClock(d.env)
	return raids.RequestRaidBans(ctx, store, raids.NewRedisDefenseCache(client), clock, channelID, sessionID, actorID, requestID, userID, includeFuture, origin)
}

func (d defenseEnvDependencies) projectState(ctx context.Context, channelID string, mutation raids.StateMutation) (raids.ProjectStateResult, error) {
	client, err := moderationCacheClient(ctx, d.env, "followDefense.projectState")
	if err != nil {
		return raids.ProjectStateResult{}, err
	}
	return raids.ProjectFollowDefenseState(ctx, raids.NewRedisDefenseCache(client), channelID, mutation)
}

func (d defenseEnvDependencies) enqueueManualAttack(ctx context.Context, eventID, channelID, channelLogin, channelName string, triggeredAt int64) error {
	client, err := moderationCacheClient(ctx, d.env, "enqueueFollowDefenseEvent")
	if err != nil {
		return err
	}
	event := defenseManualAttackEvent{
		Type: "manual_attack",
		Payload: defenseManualAttackPayload{
			EventID:      eventID,
			ChannelID:    channelID,
			ChannelLogin: channelLogin,
			ChannelName:  channelName,
			TriggeredBy:  "manual",
			TriggeredAt:  triggeredAt,
		},
	}
	encoded, err := moderationMarshalJSON(event)
	if err != nil {
		return err
	}
	dataKey := raids.FollowDefenseQueueDataKey(eventID)
	if err := client.Set(ctx, dataKey, string(encoded), 24*60*60*time.Second).Err(); err != nil {
		return err
	}
	nowMs := d.now().UnixMilli()
	return moderationRedisZAdd(client, ctx, raids.FollowDefenseQueueKey, float64(nowMs), eventID)
}

func (d defenseEnvDependencies) getStatus(ctx context.Context, channelID string) (*raids.FollowDefenseState, error) {
	client, err := moderationCacheClient(ctx, d.env, "getFollowDefenseStatus")
	if err != nil {
		return nil, err
	}
	return raids.GetFollowDefenseStatus(ctx, raids.NewRedisDefenseCache(client), channelID)
}

func defenseCanUseMode(ctx *ast.Context) bool {
	if ctx == nil {
		return false
	}
	if !ctx.EnforceFunctionPermissions {
		return true
	}
	return ctx.UserLevel >= defenseRequiredModLevel
}

func defenseAction(args []ast.Value, ctx *ast.Context) string {
	raw := ""
	if len(args) > 0 && Truthy(args[0]) {
		raw = ValueString(args[0])
	} else if ctx != nil && Truthy(ctx.Argument) {
		raw = ctx.Argument
	}
	return strings.ToLower(strings.TrimSpace(raw))
}

func defenseStreamerName(ctx *ast.Context) string {
	if ctx != nil && ctx.Streamer != nil {
		return ctx.Streamer.Name
	}
	return ""
}

func defenseCreateEventID(channelID, subjectID string, nowMs int64) string {
	return fmt.Sprintf("%s:%s:%d:%s", channelID, subjectID, nowMs, moderationRandomBase36(8))
}

func defenseTriggerAttack(ctx context.Context, deps defenseDependencies, channelID, channelLogin, channelName string) error {
	if deps == nil {
		return errors.New("follow defense dependencies are not configured")
	}
	at := deps.now()
	session, err := deps.findRaidSession(ctx, channelID, at.UnixMilli(), at)
	if err != nil {
		return err
	}
	if session != nil && session.ExpiresAt.UnixMilli() > deps.now().UnixMilli() {
		requestID := raids.RandomUUID()
		_, err := deps.requestRaidBans(ctx, channelID, session.ID, "authorized-command", requestID, "", true, "live")
		return err
	}
	eventNow := deps.now()
	nowMs := deps.now().UnixMilli()
	eventID := defenseCreateEventID(channelID, "manual-attack", eventNow.UnixMilli())
	state := &raids.FollowDefenseState{
		Mode:                 "attack",
		ChannelID:            channelID,
		ChannelLogin:         channelLogin,
		ChannelName:          channelName,
		ModeStartedAt:        nowMs,
		BurstStartedAt:       nowMs,
		ExpiresAt:            nowMs + 60_000,
		TriggeredBy:          "manual",
		LastTransitionReason: "manual_attack_command",
		LastUpdatedAt:        nowMs,
		ManualEventID:        eventID,
	}
	projected, err := deps.projectState(ctx, channelID, raids.StateMutation{
		Type:           "manual",
		State:          state,
		PreserveExpiry: true,
	})
	if err != nil {
		return err
	}
	if !projected.Changed {
		return nil
	}
	projectedLogin := channelLogin
	projectedName := channelName
	if projected.State != nil {
		projectedLogin = projected.State.ChannelLogin
		projectedName = projected.State.ChannelName
	}
	return deps.enqueueManualAttack(ctx, eventID, channelID, projectedLogin, projectedName, nowMs)
}

func botModeHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "", nil
	}
	astContext := call.Context
	if !defenseCanUseMode(astContext) {
		return "", nil
	}
	action := defenseAction(args, astContext)
	if action == "attack" {
		deps := defenseEnvDependencies{env: call.Env}
		name := defenseStreamerName(astContext)
		if err := defenseTriggerAttack(ctx, deps, astContext.BroadcasterID, name, name); err != nil {
			return nil, err
		}
		state, err := deps.getStatus(ctx, astContext.BroadcasterID)
		if err != nil {
			return nil, err
		}
		if state != nil && state.Mode == "attack" && state.ExpiresAt > moderationNowMs(call.Env) {
			return "Attack mode queued.", nil
		}
		return "Recorded raid followers queued for moderation.", nil
	}
	if action == "status" {
		deps := defenseEnvDependencies{env: call.Env}
		state, err := deps.getStatus(ctx, astContext.BroadcasterID)
		if err != nil {
			return nil, err
		}
		if state == nil || state.Mode == "normal" {
			return "Follow defense is normal.", nil
		}
		remaining := moderationSecondsUntil(moderationNowMs(call.Env), state.ExpiresAt)
		return fmt.Sprintf("Follow defense mode: %s. %ds remaining.", state.Mode, remaining), nil
	}
	return "Usage: $(bot.mode attack) or $(bot.mode status)", nil
}

func moderationRegisterDefenseFunctions(r *ast.Registry) error {
	return r.Register("bot.mode", botModeHandler, ast.FunctionMeta{
		Description:  "Follow-defense control: \"attack\" queues attack mode, \"status\" reports the current defense mode and time remaining.",
		Syntax:       "bot.mode attack|status",
		Category:     "defense",
		Examples:     []string{"bot.mode attack", "bot.mode status"},
		MinUserLevel: 7,
		Keywords:     []string{"follow defense", "attack mode", "defensa de follows", "modo ataque", "bot mode"},
	})
}
