package functions

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/raids"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	defenseRequiredModLevel = 7
	defenseQueueKey         = "twitch:follow-defense:queue"
	defenseQueueDataPrefix  = "twitch:follow-defense:queue:data:"
	defenseQueueEventTTL    = 24 * time.Hour
	defenseManualDurationMs = 60_000
)

type defenseBackend interface {
	Now() time.Time
	NewUUID() string
	RandIntN(n int) int

	FindRaidSession(ctx context.Context, channelID string, atMs int64) (bson.M, error)
	GetStatus(ctx context.Context, channelID string) (bson.M, error)
	ProjectState(ctx context.Context, channelID string, mutation bson.M) (raids.Projection, error)
	EnqueueManualAttack(ctx context.Context, eventID string, payload bson.M, scoreMs int64) error
	RaidStore(ctx context.Context) (raids.BanStore, error)
}

type defenseLiveBackend struct {
	livePlatform
}

func newDefenseLiveBackend(d Deps) *defenseLiveBackend {
	return &defenseLiveBackend{livePlatform{deps: d}}
}

func (b *defenseLiveBackend) NewUUID() string {
	return doc.NewUUID()
}

func (b *defenseLiveBackend) FindRaidSession(ctx context.Context, channelID string, atMs int64) (bson.M, error) {
	return raids.FindRaidSession(ctx, b.deps.Env, channelID, atMs)
}

func (b *defenseLiveBackend) GetStatus(ctx context.Context, channelID string) (bson.M, error) {
	return raids.GetFollowDefenseStatus(ctx, b.deps.Env, channelID)
}

func (b *defenseLiveBackend) ProjectState(ctx context.Context, channelID string, mutation bson.M) (raids.Projection, error) {
	return raids.ProjectFollowDefenseState(ctx, b.deps.Env, channelID, mutation)
}

func (b *defenseLiveBackend) EnqueueManualAttack(ctx context.Context, eventID string, event bson.M, scoreMs int64) error {
	if b.deps.Env == nil || b.deps.Env.Redis == nil {
		return errors.New("redis provider unavailable")
	}
	rdb, err := b.deps.Env.Redis.Client(ctx, "enqueueFollowDefenseEvent")
	if err != nil {
		return err
	}
	encoded, err := doc.MarshalString(event)
	if err != nil {
		return err
	}
	if err := rdb.Set(ctx, defenseQueueDataPrefix+eventID, encoded, defenseQueueEventTTL).Err(); err != nil {
		return err
	}
	return rdb.ZAdd(ctx, defenseQueueKey, redis.Z{
		Score:  float64(scoreMs),
		Member: eventID,
	}).Err()
}

func (b *defenseLiveBackend) RaidStore(ctx context.Context) (raids.BanStore, error) {
	if b.deps.Env == nil || b.deps.Env.Mongo == nil {
		return nil, errors.New("mongo provider unavailable")
	}
	db, err := b.deps.Env.Mongo.Database(ctx, "raid-sessions")
	if err != nil {
		return nil, err
	}
	return raids.NewSessions(db, b.deps.Env), nil
}

func registerDefense(r *ast.Registry, d Deps) error {
	return registerDefenseWithBackend(r, newDefenseLiveBackend(d))
}

func registerDefenseWithBackend(r *ast.Registry, b defenseBackend) error {
	h := &defenseHandlers{backend: b}
	return r.Register("bot.mode", h.botMode, &ast.Metadata{
		Description:  "Follow-defense control: \"attack\" queues attack mode, \"status\" reports the current defense mode and time remaining.",
		Syntax:       "bot.mode attack|status",
		Category:     "defense",
		Examples:     []string{"bot.mode attack", "bot.mode status"},
		MinUserLevel: defenseRequiredModLevel,
		Keywords:     []string{"follow defense", "attack mode", "defensa de follows", "modo ataque", "bot mode"},
	})
}

type defenseHandlers struct {
	backend defenseBackend
}

func defenseCanUseMode(ec *ast.ExecutionContext) bool {
	if ec.SkipFunctionPermissions {
		return true
	}
	return ec.UserLevel >= defenseRequiredModLevel
}

func defenseActionArg(c *ast.Call) string {
	raw := c.Exec.Argument
	if argumentTruthy(arg(c, 0)) {
		raw = ast.JSString(arg(c, 0))
	}
	return ast.Lower(doc.TrimSpace(raw))
}

func (h *defenseHandlers) botMode(c *ast.Call) (ast.Value, error) {
	if !defenseCanUseMode(c.Exec) {
		return "", nil
	}

	action := defenseActionArg(c)
	if action == "attack" {
		streamerName := ""
		if c.Exec.Streamer != nil {
			streamerName = c.Exec.Streamer.Name
		}
		if err := h.triggerAttackMode(c.Ctx, c.Exec.BroadcasterID, streamerName, streamerName); err != nil {
			return nil, err
		}
		current, err := h.backend.GetStatus(c.Ctx, c.Exec.BroadcasterID)
		if err != nil {
			return nil, err
		}
		if current != nil && doc.String(current, "mode") == "attack" && doc.Int(current, "expiresAt") > h.backend.Now().UnixMilli() {
			return "Attack mode queued.", nil
		}
		return "Recorded raid followers queued for moderation.", nil
	}

	if action == "status" {
		state, err := h.backend.GetStatus(c.Ctx, c.Exec.BroadcasterID)
		if err != nil {
			return nil, err
		}
		mode := doc.String(state, "mode")
		if state == nil || mode == "" || mode == "normal" {
			return "Follow defense is normal.", nil
		}
		diffMs := doc.Float(state, "expiresAt") - float64(h.backend.Now().UnixMilli())
		remaining := int64(math.Ceil(diffMs / 1000.0))
		if remaining < 0 {
			remaining = 0
		}
		return fmt.Sprintf("Follow defense mode: %s. %ds remaining.", mode, remaining), nil
	}

	return "Usage: $(bot.mode attack) or $(bot.mode status)", nil
}

func (h *defenseHandlers) triggerAttackMode(ctx context.Context, channelID, channelLogin, channelName string) error {
	nowMs := h.backend.Now().UnixMilli()
	session, err := h.backend.FindRaidSession(ctx, channelID, nowMs)
	if err != nil {
		return err
	}
	if session != nil && doc.Time(session["expiresAt"]).UnixMilli() > h.backend.Now().UnixMilli() {
		store, err := h.backend.RaidStore(ctx)
		if err != nil {
			return err
		}
		return raids.RequestLiveRaidBans(ctx, store, channelID, doc.String(session["_id"]), h.backend.NewUUID())
	}

	nowMs = h.backend.Now().UnixMilli()
	eventID := fmt.Sprintf("%s:manual-attack:%d:%s", channelID, nowMs, moderationBase36Token(h.backend.RandIntN, 8))
	state := bson.M{
		"mode":                 "attack",
		"channelID":            channelID,
		"channelLogin":         channelLogin,
		"channelName":          channelName,
		"modeStartedAt":        nowMs,
		"burstStartedAt":       nowMs,
		"expiresAt":            nowMs + defenseManualDurationMs,
		"triggeredBy":          "manual",
		"lastTransitionReason": "manual_attack_command",
		"lastUpdatedAt":        nowMs,
		"manualEventID":        eventID,
	}
	projected, err := h.backend.ProjectState(ctx, channelID, bson.M{
		"type":           "manual",
		"state":          state,
		"preserveExpiry": true,
	})
	if err != nil {
		return err
	}
	if !projected.Changed {
		return nil
	}
	event := bson.M{
		"type": "manual_attack",
		"payload": bson.M{
			"eventID":      eventID,
			"channelID":    channelID,
			"channelLogin": doc.String(projected.State, "channelLogin"),
			"channelName":  doc.String(projected.State, "channelName"),
			"triggeredBy":  "manual",
			"triggeredAt":  nowMs,
		},
	}
	return h.backend.EnqueueManualAttack(ctx, eventID, event, h.backend.Now().UnixMilli())
}
