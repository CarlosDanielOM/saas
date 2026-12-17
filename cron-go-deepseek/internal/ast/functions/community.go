package functions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync/atomic"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// registerCommunity registers the goals, pet, widget and roulette groups.
func registerCommunity(r *ast.Registry, deps Adapters) error {
	if err := communityRegisterGoals(r, deps); err != nil {
		return err
	}
	if err := communityRegisterPet(r, deps); err != nil {
		return err
	}
	if err := communityRegisterWidget(r, deps); err != nil {
		return err
	}
	if err := communityRegisterRoulette(r, deps); err != nil {
		return err
	}
	return nil
}

// communityJSONStringify mirrors JSON.stringify for values produced by the
// AST evaluator and our own maps/structs: compact, UTF-8 preserved and no
// HTML escaping.
func communityJSONStringify(value any) string {
	encoded, err := wire.MarshalJSON(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func communitySHA256Hex(text string) string {
	return wire.SHA256Hex([]byte(text))
}

func communityNow(env *platform.Env) time.Time {
	return platform.Now(env)
}

func communityNowMillis(env *platform.Env) int64 {
	return platform.Now(env).UnixMilli()
}

func communityParseDate(value string) (time.Time, bool) {
	if value == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999Z0700",
		"2006-01-02T15:04:05Z0700",
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, value); err == nil && !parsed.IsZero() {
			return parsed, true
		}
	}
	return time.Time{}, false
}

func communityRuneLen(text string) int {
	return doc.RuneLen(text)
}

func communityTruncateRunes(text string, max int) string {
	return doc.LimitRunes(text, max)
}

var communityUUIDCounter atomic.Uint64

func communityUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		n := uint64(time.Now().UnixNano()) ^ (communityUUIDCounter.Add(1) * 0x9e3779b97f4a7c15)
		for i := range b {
			b[i] = byte(n >> (uint(i%8) * 8))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[0:4]) + "-" + hex.EncodeToString(b[4:6]) + "-" +
		hex.EncodeToString(b[6:8]) + "-" + hex.EncodeToString(b[8:10]) + "-" + hex.EncodeToString(b[10:16])
}

func communityLogFailure(ctx context.Context, env *platform.Env, worker, message string, fields map[string]any) {
	if ctx == nil {
		ctx = context.Background()
	}
	logAstError(ctx, env, platform.LogLevelError, worker, message, fields)
}

// communityWakeup sends one best-effort pub/sub hint without ever changing an
// action's outcome. Hints are disposable, so connection or publish failures are
// ignored and bounded by a short timeout.
func communityWakeup(ctx context.Context, env *platform.Env, caller, channel, message string) {
	if env == nil || env.Cache == nil {
		return
	}
	defer func() { _ = recover() }()
	if ctx == nil {
		ctx = context.Background()
	}
	wakeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 500*time.Millisecond)
	defer cancel()
	client, err := env.Cache.Client(wakeCtx, caller)
	if err != nil || client == nil {
		return
	}
	_ = client.Publish(wakeCtx, channel, message).Err()
}
