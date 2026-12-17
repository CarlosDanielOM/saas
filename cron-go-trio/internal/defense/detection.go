package defense

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"

	"dimacron/internal/core"
	"dimacron/internal/raids"
	"github.com/redis/go-redis/v9"
)

func (s *service) trackRecent(ctx context.Context, channel string, start, now int64) error {
	ids, err := s.cache.ZRangeByScore(ctx, key(channel, "recent"), &redis.ZRangeBy{Min: decimal(start), Max: decimal(now)}).Result()
	if err != nil || len(ids) == 0 {
		return err
	}
	members := make([]redis.Z, len(ids))
	for i, id := range ids {
		members[i] = redis.Z{Member: id, Score: float64(now)}
	}
	return s.cache.ZAdd(ctx, key(channel, "tracked"), members...).Err()
}

func (s *service) tracked(ctx context.Context, channel string) ([]string, error) {
	return s.cache.ZRangeByScore(ctx, key(channel, "tracked"), &redis.ZRangeBy{Min: "0", Max: decimal(s.ms())}).Result()
}

func (s *service) banTracked(ctx context.Context, channel string, required bool, authorized *int64, waveStart int64) error {
	ids, err := s.tracked(ctx, channel)
	if err != nil {
		return err
	}
	for offset := 0; offset < len(ids); offset += 200 {
		keys := make([]string, 0, 200)
		for _, id := range ids[offset:min(len(ids), offset+200)] {
			keys = append(keys, key(channel, "follow:"+id))
		}
		values, err := s.cache.MGet(ctx, keys...).Result()
		if err != nil {
			return err
		}
		follows := make([]M, 0, len(values))
		for _, raw := range values {
			f := parse(raw)
			if f == nil && required {
				return errors.New("Missing required follow defense payload in wave")
			}
			if f != nil && (authorized == nil || date(f["followedAt"]).UnixMilli() >= waveStart) {
				follows = append(follows, f)
			}
		}
		if err = s.enqueueWave(ctx, channel, follows, authorized); err != nil {
			return err
		}
	}
	return nil
}

func (s *service) duringAttack(ctx context.Context, f, prefs, state M, durable bool) error {
	channel, event := str(f["channelID"]), str(f["eventID"])
	if state["triggerEventID"] == event {
		if err := s.announce(ctx, prefs, state, "attack"); err != nil {
			return err
		}
		// A crash after projecting the transition may have left a partial wave.
		if durable {
			return s.banTracked(ctx, channel, true, nil, 0)
		}
	}
	payload, err := cached(ctx, s.cache, key(channel, "follow:"+event))
	if err != nil {
		return err
	}
	if payload == nil {
		if durable {
			return fmt.Errorf("Missing required follow defense payload: %s", event)
		}
		return nil
	}
	return EnqueueFollowDefenseBan(ctx, s.env, payload, attackReason)
}

type detection struct {
	recent, wave                 int64
	threshold                    float64
	fresh, raidProtected, marker bool
}

func (d detection) candidate(prefs M) (mode, reason string) {
	if !d.fresh {
		return "", ""
	}
	total := max(d.recent, d.wave)
	if !d.raidProtected && prefs["attackModeEnabled"] == true && float64(total) >= d.threshold {
		if float64(d.recent) >= d.threshold {
			return "attack", "attack_threshold"
		}
		return "attack", "sustained_attack_threshold"
	}
	protection := integer(prefs["protectionThresholdB"])
	if prefs["protectionModeEnabled"] == true && total >= protection {
		if d.marker {
			return "protection", "raid_protection_tracking"
		}
		if d.recent >= protection {
			return "protection", "protection_threshold"
		}
		return "protection", "sustained_protection_threshold"
	}
	if prefs["silentModeEnabled"] == true && d.recent >= integer(prefs["silentThresholdX"]) {
		return "silent", "silent_threshold"
	}
	return "", ""
}

func (s *service) handleFollow(ctx context.Context, f, session M, recorded bool) error {
	prefs, err := s.preferences(ctx, f)
	if err != nil || prefs["enabled"] != true {
		return err
	}
	channel, event := str(f["channelID"]), str(f["eventID"])
	now := s.ms()
	expires, durable := f["moderationExpiresAt"]
	if durable && integer(expires) <= now {
		return nil
	}
	score := now
	if at := date(f["followedAt"]); !at.IsZero() {
		score = at.UnixMilli()
	}
	window := integer(prefs["silentWindowYSeconds"]) * 1000
	start := now - window
	recent, tracked := key(channel, "recent"), key(channel, "tracked")
	if err = s.put(ctx, key(channel, "follow:"+event), f, ttl(s.env)); err != nil {
		return err
	}
	member := redis.Z{Score: float64(score), Member: event}
	if err = s.cache.ZAdd(ctx, recent, member).Err(); err != nil {
		return err
	}
	retention := config(s.env, "RECENT_RETENTION_SECONDS", 300, 60)
	if err = s.cache.ZRemRangeByScore(ctx, recent, "-inf", decimal(now-retention*1000)).Err(); err != nil {
		return err
	}
	if !recorded {
		session, err = raids.RecordRaidFollow(ctx, s.env, f)
		if err != nil {
			return err
		}
	}
	marker := session
	if marker == nil {
		marker, err = raids.GetRaidMarker(ctx, s.env, channel)
		if err != nil {
			return err
		}
	}
	projected, err := raids.ProjectFollowDefenseState(ctx, s.env, channel, nil)
	if err != nil {
		return err
	}
	active := projected.State
	if integer(active["expiresAt"]) <= s.ms() {
		active = nil
	}
	raidWave := str(active["raidSessionID"]) != ""
	if session != nil {
		current, err := raids.FindRaidSession(ctx, s.env, channel, now)
		if err != nil || current["_id"] != session["_id"] {
			return err
		}
	}
	if durable && active != nil && score < integer(active["burstStartedAt"])-window {
		return nil
	}
	if marker != nil || active != nil && active["mode"] != "normal" {
		if err = s.cache.ZAdd(ctx, tracked, member).Err(); err != nil {
			return err
		}
	}
	count, err := s.cache.ZCount(ctx, recent, decimal(start), decimal(now)).Result()
	if err != nil {
		return err
	}
	d := detection{recent: count, wave: count, threshold: math.Inf(1), fresh: score >= start && (!durable || integer(expires) > s.ms()), marker: marker != nil, raidProtected: marker != nil || raidWave}
	if active != nil && d.fresh && count >= integer(prefs["silentThresholdX"]) {
		d.wave, err = s.cache.ZCount(ctx, tracked, decimal(integer(active["burstStartedAt"])-window), decimal(now)).Result()
		if err != nil {
			return err
		}
		refreshed := maps.Clone(active)
		refreshed["expiresAt"] = score + integer(prefs["silentDurationSeconds"])*1000
		_, err = raids.ProjectFollowDefenseState(ctx, s.env, channel, M{"type": "refresh", "state": refreshed, "moderationExpiresAt": expires})
		if err != nil {
			return err
		}
	}
	if active["mode"] == "attack" && session == nil && !raidWave {
		return s.duringAttack(ctx, f, prefs, active, durable)
	}
	if prefs["attackThreshold"] != nil {
		d.threshold = num(prefs["attackThreshold"])
	} else if !d.raidProtected && prefs["attackModeEnabled"] == true {
		d.threshold, err = s.baselineThreshold(ctx, channel)
		if err != nil {
			return err
		}
	}
	mode, reason := d.candidate(prefs)
	if active["mode"] == "protection" && !d.raidProtected && mode != "attack" {
		if active["triggerEventID"] == event {
			return s.announce(ctx, prefs, active, "protection")
		}
		return nil
	}
	if mode == "" {
		return nil
	}
	if err = s.trackRecent(ctx, channel, start, now); err != nil {
		return err
	}
	state, err := s.transition(ctx, f, prefs, session, mode, reason)
	if err != nil || state == nil || mode == "silent" || d.raidProtected {
		return err
	}
	if err = s.announce(ctx, prefs, state, mode); err != nil {
		return err
	}
	if mode == "attack" {
		return s.banTracked(ctx, channel, durable, nil, 0)
	}
	return nil
}

func stateFor(f, prefs M, started, now int64, mode, trigger, reason string) M {
	return M{"mode": mode, "channelID": f["channelID"], "channelLogin": str(f["channelLogin"]), "channelName": str(f["channelName"]),
		"modeStartedAt": started, "burstStartedAt": started, "expiresAt": started + integer(prefs["silentDurationSeconds"])*1000,
		"triggeredBy": trigger, "lastTransitionReason": reason, "lastUpdatedAt": now}
}

func (s *service) transition(ctx context.Context, f, prefs, session M, mode, reason string) (M, error) {
	channel := str(f["channelID"])
	now := s.ms()
	started := now
	expires, durable := f["moderationExpiresAt"]
	if durable {
		if integer(expires) <= now {
			return nil, nil
		}
		started = date(f["followedAt"]).UnixMilli()
	}
	state := stateFor(f, prefs, started, now, mode, "threshold", reason)
	if integer(state["expiresAt"]) <= now {
		return nil, nil
	}
	if durable {
		state["triggerEventID"] = f["eventID"]
	}
	if session != nil {
		state["raidSessionID"] = session["_id"]
		state["raidStartedAt"] = date(session["startedAt"]).UnixMilli()
	}
	p, err := raids.ProjectFollowDefenseState(ctx, s.env, channel, M{"type": "transition", "state": state, "moderationExpiresAt": expires})
	if err != nil {
		return nil, err
	}
	if !p.Changed && p.State["triggerEventID"] != f["eventID"] {
		return nil, nil
	}
	if p.Changed {
		s.logBoth(ctx, "info", "Follow defense mode transition", core.Fields{"worker": "follow_defense", "channelID": channel, "mode": mode, "triggeredBy": "threshold", "reason": reason})
	}
	return p.State, nil
}

func (s *service) manual(ctx context.Context, f M) error {
	channel, at := str(f["channelID"]), integer(f["triggeredAt"])
	fence, err := raids.CancelledThrough(ctx, s.env, channel)
	if err != nil || at <= fence {
		return err
	}
	prefs, err := s.preferences(ctx, f)
	if err != nil || prefs["enabled"] != true || prefs["attackModeEnabled"] != true {
		return err
	}
	existing, err := raids.ProjectFollowDefenseState(ctx, s.env, channel, nil)
	if err != nil {
		return err
	}
	state := existing.State
	if state["manualEventID"] != f["eventID"] || integer(state["expiresAt"]) != at+integer(prefs["silentDurationSeconds"])*1000 {
		state = stateFor(f, prefs, at, s.ms(), "attack", "manual", "manual_attack_command")
		state["manualEventID"] = f["eventID"]
		p, err := raids.ProjectFollowDefenseState(ctx, s.env, channel, M{"type": "manual", "state": state})
		if err != nil || !p.Changed {
			return err
		}
		state = p.State
	}
	if state == nil {
		return nil
	}
	if err = s.announce(ctx, prefs, state, "attack"); err != nil {
		return err
	}
	if err = s.banTracked(ctx, channel, false, &at, integer(state["burstStartedAt"])-integer(prefs["silentWindowYSeconds"])*1000); err != nil {
		return err
	}
	return s.persist(ctx, state)
}
