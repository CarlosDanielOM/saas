package raids

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
)

func durationMS(settings M) int64 {
	n := doc.Number(settings["silentDurationSeconds"])
	if n == 0 || !doc.IsFinite(n) {
		n = 60
	}
	return int64(n * 1000)
}

func activated(state M, id string, now time.Time) bool {
	return state["raidRequestID"] == id && state["mode"] == "attack" && ms(state["expiresAt"]) > now.UnixMilli()
}

func raidState(marker, session, settings, current M, now int64) M {
	at := ms(marker["createdAt"])
	state := M{"mode": "protection", "channelID": marker["channelID"], "channelLogin": str(marker["channelLogin"]), "channelName": str(marker["channelName"]),
		"modeStartedAt": at, "burstStartedAt": at, "expiresAt": now + durationMS(settings), "triggeredBy": "threshold",
		"lastTransitionReason": "raid_session_tracking", "lastUpdatedAt": now, "raidSessionID": session["_id"], "raidStartedAt": at}
	if settings["resetAttackOnNewRaid"] == false && settings["attackModeEnabled"] != false && current["mode"] == "attack" && ms(current["expiresAt"]) > now {
		state["mode"], state["triggeredBy"], state["lastTransitionReason"], state["expiresAt"] = "attack", "manual", "configured_raid_carryover", current["expiresAt"]
	}
	return state
}

func ApplyRaidSessionMarker(ctx context.Context, env *core.Env, marker M) error {
	if str(marker["eventID"]) == "" || !validNumber(marker["createdAt"]) || !validNumber(marker["expiresAt"]) {
		return errors.New("Invalid raid identity")
	}
	if ms(marker["createdAt"]) > env.Clock.Now().UnixMilli() {
		return nil
	}
	s, err := sessionsFor(ctx, env)
	if err != nil {
		return err
	}
	session, err := s.record(ctx, marker)
	if err != nil {
		return err
	}
	if err = storeMarker(ctx, env, marker); err != nil {
		return err
	}
	if session == nil || ms(marker["expiresAt"]) <= s.now().UnixMilli() || session["endedAt"] != nil {
		return nil
	}
	channel := str(marker["channelID"])
	settings, err := s.FindSettings(ctx, channel)
	if err != nil {
		return err
	}
	current, err := GetFollowDefenseStatus(ctx, env, channel)
	if err != nil || settings["enabled"] == false {
		return err
	}
	state := raidState(marker, session, settings, current, s.now().UnixMilli())
	projected, err := ProjectFollowDefenseState(ctx, env, channel, M{"type": "raid", "state": state})
	if err != nil {
		return err
	}
	out := projected.State
	if out["raidSessionID"] == session["_id"] && out["mode"] == "attack" && out["lastTransitionReason"] == "configured_raid_carryover" && ms(out["expiresAt"]) > s.now().UnixMilli() {
		_, err = requestRaidBans(ctx, s, banTarget{channel: channel, session: str(session["_id"]), actor: "configured-raid-carryover", request: "carry:" + str(marker["eventID"]), future: true, origin: "live"})
	}
	return err
}

type banTarget struct {
	channel, session, actor, request, user, origin string
	future                                         bool
}

type requestError struct {
	status  int
	message string
}

func (e requestError) Error() string { return e.message }

var conflict = requestError{409, "Request identity already used with different targets"}

func accepted(row M) bool {
	switch row["status"] {
	case "pending", "active", "completed":
		return true
	}
	return false
}

func (target banTarget) matches(row M) bool {
	origin := str(row["origin"])
	if origin == "" {
		origin = "history"
	}
	return row["userID"] == target.user && origin == target.origin
}

func (target banTarget) authorize(session, state, prior M, tier string, now time.Time) (paid, future bool, err error) {
	paid = tier == billing.Pro || tier == billing.Premium
	if target.user != "" && tier != billing.Pro {
		return false, false, requestError{403, "Pro is required to ban individual raid followers from history"}
	}
	if target.origin == "history" && !paid {
		return false, false, requestError{403, "Premium is required to ban raid sessions from history"}
	}
	if prior != nil && !target.matches(prior) {
		return false, false, conflict
	}
	live := target.user == "" && target.future && session["endedAt"] == nil && date(session["captureUntil"]).After(now) &&
		ms(state["expiresAt"]) > now.UnixMilli() && state["raidSessionID"] == target.session &&
		((paid && str(state["mode"]) != "" && state["mode"] != "normal") || state["mode"] == "protection" || state["mode"] == "attack")
	if !paid && !accepted(prior) && !live {
		return false, false, requestError{409, "Free channels can activate raid attack mode only while live protection is active"}
	}
	future, ok := prior["includeFuture"].(bool)
	if !ok {
		future = live
	}
	return paid, future, nil
}

// RequestLiveRaidBans is the authorized bot.mode attack path. The caller
// cannot supply a different actor, target user or history origin.
func RequestLiveRaidBans(ctx context.Context, store BanStore, channel, session, request string) error {
	_, err := requestRaidBans(ctx, store, banTarget{channel: channel, session: session, actor: "authorized-command", request: request, future: true, origin: "live"})
	return err
}

func requestRaidBans(ctx context.Context, s BanStore, t banTarget) (M, error) {
	session, err := s.FindActiveSession(ctx, t.channel, t.session, s.Now())
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, requestError{404, "Raid session expired or not found"}
	}
	settings, err := s.FindSettings(ctx, t.channel)
	if err != nil {
		return nil, err
	}
	if settings["enabled"] == false || settings["attackModeEnabled"] == false {
		return nil, requestError{409, "Enable Follow Defense and attack mode first"}
	}
	if t.user != "" {
		ok, err := s.HasFollower(ctx, t.channel, t.session, t.user)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, requestError{404, "Follower not in this session"}
		}
	}
	id := identity(t.channel, t.session, t.request)
	state, err := s.GetStatus(ctx, t.channel)
	if err != nil {
		return nil, err
	}
	prior, err := s.FindRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	tier, err := s.FindOwnerPlanTier(ctx, t.channel)
	if err != nil {
		return nil, err
	}
	// Avoid writing an already-cancelled request. Recheck the fence after
	// upsert as in raid_sessions.ts to catch cancellation during admission.
	var through int64
	if prior == nil {
		through, err = s.CancelledThrough(ctx, t.channel)
		if err != nil {
			return nil, err
		}
	}
	now := doc.JSTime(s.Now())
	if !date(session["expiresAt"]).After(now) {
		return nil, requestError{404, "Raid session expired or not found"}
	}
	paid, future, err := t.authorize(session, state, prior, tier, now)
	if err != nil {
		return nil, err
	}
	cancelled := requestError{409, "This request expired or was cancelled; confirm a new request"}
	if prior == nil {
		if now.UnixMilli() <= through {
			return nil, cancelled
		}
		status := "pending"
		if future {
			status = "authorizing"
		}
		err = s.InsertRequest(ctx, id, M{"channelID": t.channel, "sessionID": t.session, "actorID": t.actor, "userID": t.user,
			"includeFuture": future, "origin": t.origin, "status": status, "requestedAt": now, "expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * day),
			"lockedUntil": epoch, "leaseToken": "", "nextAttemptAt": epoch})
		if err != nil {
			return nil, err
		}
	}
	request, err := s.FindRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	through, err = s.CancelledThrough(ctx, t.channel)
	if err != nil {
		return nil, err
	}
	if request["status"] == "cancelled" || request["status"] == "expired" ||
		!date(request["expiresAt"]).After(s.Now()) || date(request["requestedAt"]).UnixMilli() <= through {
		return nil, cancelled
	}
	if !t.matches(request) || request["channelID"] != t.channel || request["sessionID"] != t.session || request["includeFuture"] != future {
		return nil, conflict
	}
	if accepted(prior) || accepted(request) {
		return request, nil
	}
	if t.user == "" && future {
		if err = activate(ctx, s, t, request, settings, session, paid); err != nil {
			return nil, err
		}
	}
	if request["status"] == "authorizing" {
		if err = s.UpdateRequest(ctx, M{"_id": id, "status": "authorizing"}, M{"status": "pending"}); err != nil {
			return nil, err
		}
		request, err = s.FindRequest(ctx, id)
		if err != nil {
			return nil, err
		}
		if !accepted(request) {
			return nil, requestError{409, "Attack activation expired or was cancelled; confirm a new request"}
		}
	}
	return request, nil
}

func activate(ctx context.Context, s BanStore, t banTarget, request, settings, session M, paid bool) error {
	id := str(request["_id"])
	if err := s.SetSessionManualRequest(ctx, t.session, id); err != nil {
		return err
	}
	started := date(request["requestedAt"]).UnixMilli()
	state := M{"mode": "attack", "channelID": t.channel, "channelLogin": "", "channelName": "", "modeStartedAt": started,
		"burstStartedAt": date(session["startedAt"]).UnixMilli(), "expiresAt": started + durationMS(settings), "triggeredBy": "manual",
		"lastTransitionReason": "manual_raid_session", "lastUpdatedAt": s.Now().UnixMilli(), "raidSessionID": t.session, "raidRequestID": id}
	p, err := s.ProjectState(ctx, t.channel, M{"type": "session_attack", "state": state})
	if err != nil {
		return err
	}
	if p.Changed {
		return s.MarkFollowersEligible(ctx, t.channel, t.session, id, date(request["requestedAt"]), s.Now())
	}
	if p.State["raidRequestID"] == id && ms(p.State["expiresAt"]) > s.Now().UnixMilli() {
		return nil
	}
	if !paid {
		if err = s.UpdateRequest(ctx, M{"_id": id}, M{"status": "cancelled"}); err != nil {
			return err
		}
		return requestError{409, "Live protection ended before attack mode could be activated"}
	}
	request["includeFuture"] = false
	return s.UpdateRequest(ctx, M{"_id": id}, M{"includeFuture": false})
}
