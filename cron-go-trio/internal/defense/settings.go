package defense

import (
	"context"
	"math"
	"time"

	"dimacron/internal/doc"
)

func normalize(channel, name string, raw M) M {
	if stored := str(raw["channel"]); stored != "" {
		name = stored
	}
	lang := "en"
	if raw["language"] == "es" {
		lang = "es"
	}
	out := M{"channelID": channel, "channel": name, "language": lang, "baselineFollowsPerHour": raw["baselineFollowsPerHour"], "attackThreshold": nil}
	for _, k := range []string{"enabled", "silentModeEnabled", "protectionModeEnabled", "attackModeEnabled"} {
		out[k] = raw[k] != false
	}
	for k, defaultValue := range map[string]int64{"silentThresholdX": 10, "silentWindowYSeconds": 5, "protectionThresholdB": 100, "attackThreshold": 500, "silentDurationSeconds": 60, "settingsVersion": 1} {
		if k == "attackThreshold" && raw[k] == nil {
			continue
		}
		n := num(raw[k])
		if !doc.IsFinite(n) || n < 1 {
			out[k] = defaultValue
		} else {
			out[k] = int64(math.Round(n))
		}
	}
	return out
}

func (s *service) preferences(ctx context.Context, f M) (M, error) {
	channel, name := str(f["channelID"]), str(f["channelName"])
	if name == "" {
		name = str(f["channelLogin"])
	}
	k := key(channel, "settings")
	raw, err := cached(ctx, s.cache, k)
	if err != nil {
		return nil, err
	}
	if raw != nil {
		return normalize(channel, name, raw), nil
	}
	raw, err = one(s.coll(settings).FindOne(ctx, M{"channelID": channel}))
	if err != nil {
		return nil, err
	}
	prefs := normalize(channel, name, raw)
	return prefs, s.put(ctx, k, prefs, 0)
}

const attackReason = "DimaBot follow defense attack mode"

var messages = map[string]map[string]string{
	"en": {"protection": "⚠️ Follow flood detected! Follow protection enabled. Use !defmode to activate attack mode.", "attack": "🚨 Attack mode activated! Banning all followers from this wave."},
	"es": {"protection": "⚠️ ¡Avalancha de follows detectada! Protección de follows activada. Usa !defmode para activar el modo ataque.", "attack": "🚨 ¡Modo ataque activado! Baneando todos los follows de esta ola."},
}

func (s *service) announce(ctx context.Context, prefs, state M, mode string) error {
	event := str(state["triggerEventID"])
	if event == "" {
		event = str(state["manualEventID"])
	}
	if event == "" {
		event = str(state["version"])
	}
	if event == "" {
		event = decimal(integer(state["modeStartedAt"]))
	}
	a := newAction(str(state["channelID"]), event, "announcement", mode, time.UnixMilli(integer(state["modeStartedAt"])), s.now())
	a["message"] = messages[str(prefs["language"])][mode]
	return s.enqueue(ctx, a)
}
