package defense

import (
	"context"
	"fmt"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
)

// These three events also appear in channel debug logs. A missing diagnostic
// must never turn a completed decision into another moderation attempt.
func (s *service) logBoth(ctx context.Context, level, message string, data core.Fields) {
	data["message"] = message
	switch level {
	case "error":
		s.env.Log.Error(message, data)
	case "warn":
		s.env.Log.Warn(message, data)
	default:
		s.env.Log.Info(message, data)
	}
	now := s.now()
	entry := M{"data": data, "timestamp": now.Format("1/2/2006, 3:04:05 PM"), "level": level, "platform": "twitch"}
	scope := str(data["channelID"])
	if scope == "" {
		scope = "global"
	} else {
		entry["channelId"] = scope
	}
	raw, err := doc.Marshal(entry)
	if err != nil {
		return
	}
	key := fmt.Sprintf("logger:twitch:%s:%s:%d-%s", scope, level, now.UnixMilli(), doc.NewUUID()[:4])
	logCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = s.cache.Set(logCtx, key, raw, 7*day).Err()
}
