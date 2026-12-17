package raids

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// BackfillEvent is one domain_event row read by backfillRaidSession.
type BackfillEvent struct {
	ID          string
	EventKey    string
	OccurredAt  time.Time
	JournaledAt time.Time
	UserID      any
	UserLogin   any
	UserName    any
}

// DefenseSettings captures the follow-defense settings fields raid sessions
// read, preserving undefined-vs-false semantics.
type DefenseSettings struct {
	Present              bool
	Enabled              *bool
	AttackModeEnabled    *bool
	ResetAttackOnNewRaid *bool
	SilentDurationValue  *float64
}

func boolPtrField(raw map[string]any, key string) *bool {
	if raw == nil {
		return nil
	}
	v, ok := raw[key]
	if !ok || v == nil {
		return nil
	}
	if b, ok := v.(bool); ok {
		return &b
	}
	return nil
}

func floatPtrField(raw map[string]any, key string) *float64 {
	if raw == nil {
		return nil
	}
	v, ok := raw[key]
	if !ok || v == nil {
		return nil
	}
	switch n := v.(type) {
	case float64:
		return &n
	case float32:
		f := float64(n)
		return &f
	case int:
		f := float64(n)
		return &f
	case int32:
		f := float64(n)
		return &f
	case int64:
		f := float64(n)
		return &f
	}
	return nil
}

func ParseDefenseSettings(raw map[string]any) DefenseSettings {
	if raw == nil {
		return DefenseSettings{}
	}
	return DefenseSettings{
		Present:              true,
		Enabled:              boolPtrField(raw, "enabled"),
		AttackModeEnabled:    boolPtrField(raw, "attackModeEnabled"),
		ResetAttackOnNewRaid: boolPtrField(raw, "resetAttackOnNewRaid"),
		SilentDurationValue:  floatPtrField(raw, "silentDurationSeconds"),
	}
}

func (s DefenseSettings) EnabledIsFalse() bool {
	return s.Enabled != nil && !*s.Enabled
}

func (s DefenseSettings) AttackModeDisabled() bool {
	return s.AttackModeEnabled != nil && !*s.AttackModeEnabled
}

func (s DefenseSettings) ResetOnNewRaidIsFalse() bool {
	return s.ResetAttackOnNewRaid != nil && !*s.ResetAttackOnNewRaid
}

func (s DefenseSettings) AttackModeNotFalse() bool {
	return s.AttackModeEnabled == nil || *s.AttackModeEnabled
}

func (s DefenseSettings) SilentDurationSeconds() float64 {
	if s.SilentDurationValue != nil && *s.SilentDurationValue != 0 && !math.IsNaN(*s.SilentDurationValue) {
		return *s.SilentDurationValue
	}
	return 60
}

// SessionStore is the narrow MongoDB persistence boundary for raid sessions
// and the follow-defense records raid sessions create.
type SessionStore interface {
	FindRaidSessionAt(ctx context.Context, channelID string, at, wallNow time.Time) (*RaidSession, error)
	FindRaidSessionForRequest(ctx context.Context, sessionID, channelID string, now time.Time) (*RaidSession, error)
	FindNextSessionStart(ctx context.Context, channelID string, after time.Time) (*RaidSession, error)
	InsertRaidSession(ctx context.Context, id string, setOnInsert map[string]any) error
	FindRaidSessionByID(ctx context.Context, id string) (*RaidSession, error)
	RepairEarlierSessionEnds(ctx context.Context, channelID string, before time.Time) error
	SetSessionEndedAt(ctx context.Context, id string, endedAt time.Time) error
	SetSessionCaptureUntilMax(ctx context.Context, id string, captureUntil time.Time) error
	SetSessionBackfillCursor(ctx context.Context, id, oldCursor, newCursor string, done bool) error
	SetSessionManualRequest(ctx context.Context, id, requestID string) error
	FindSessionForRetentionWiden(ctx context.Context, now time.Time) (*RaidSession, error)
	WidenSessionRetention(ctx context.Context, id string, expiresAt, purgeAt time.Time) error
	FindSessionForBackfill(ctx context.Context, now time.Time) (*RaidSession, error)
	ExistsSessionRetentionWiden(ctx context.Context, now time.Time) (bool, error)
	ExistsSessionBackfill(ctx context.Context, now time.Time) (bool, error)
	FindBackfillEvents(ctx context.Context, channelID string, startedAt, backfillUntil time.Time, cursor string, limit int) ([]BackfillEvent, error)

	UpdateFollowersForSession(ctx context.Context, channelID string, markerAt time.Time, nextStart *time.Time, sessionID string, purgeAt time.Time) error
	FindLastFollowerFollowedAt(ctx context.Context, sessionID string) (*time.Time, error)
	UpsertFollower(ctx context.Context, id string, setOnInsert map[string]any) error
	ReassignFollowerSession(ctx context.Context, id, sessionID string, purgeAt time.Time) error
	AddEligibleRequest(ctx context.Context, followerID, sessionID, requestID string) error
	ExistsFollowerInSession(ctx context.Context, sessionID, channelID, userID string) (bool, error)
	AddEligibleRequestsToWindow(ctx context.Context, channelID, sessionID string, from, to time.Time, requestID string) error
	FindModerationFollowers(ctx context.Context, request RaidRequest) ([]RaidFollower, error)
	MarkFollowerQueued(ctx context.Context, followerID, sessionID, requestID string) error
	WidenFollowerPurge(ctx context.Context, sessionID string, purgeAt time.Time) error

	FindRequestByID(ctx context.Context, id string) (*RaidRequest, error)
	InsertRequest(ctx context.Context, id string, setOnInsert map[string]any) error
	UpdateRequestStatus(ctx context.Context, id, status string) error
	SetRequestIncludeFuture(ctx context.Context, id string, include bool) error
	AuthorizeRequestToPending(ctx context.Context, id string) error
	ActivateCompletedRequest(ctx context.Context, id string, now time.Time) error
	ExpireRequests(ctx context.Context, now time.Time) error
	FindStaleAuthorizing(ctx context.Context, now time.Time) (*RaidRequest, error)
	SetAuthorizingStatus(ctx context.Context, id, status string) error
	FindAndLeaseModerationRequest(ctx context.Context, now time.Time, token string) (*RaidRequest, error)
	UpdateRequestStatusFenced(ctx context.Context, id, token, status string, nextAttemptAt time.Time) error
	CancelRequestFenced(ctx context.Context, id, token string) error
	ReleaseRequestLease(ctx context.Context, id, token string) error
	ExistsReadyAuthorizing(ctx context.Context, now time.Time) (bool, error)
	ExistsReadyModerationRequest(ctx context.Context, now time.Time) (bool, error)

	FindSettings(ctx context.Context, channelID string) (DefenseSettings, error)
	FindOwnerPlanTier(ctx context.Context, channelID string) (string, error)
	RetainControl(ctx context.Context, channelID string, expiresAt time.Time) error
	FindCancelledThrough(ctx context.Context, channelID string) (int64, error)
	InsertAction(ctx context.Context, id string, setOnInsert, set map[string]any) error
}

func RaidRetentionHours(_ any) int { return RetentionHours }

// RaidHistoryPermissions mirrors raidHistoryPermissions(tier).
func RaidHistoryPermissions(tier string) (canBanSession, canBanIndividual bool) {
	return tier == "premium" || tier == "pro", tier == "pro"
}

// GetRaidHistoryAccess mirrors getRaidHistoryAccess(channelID).
func GetRaidHistoryAccess(ctx context.Context, store SessionStore, channelID string) (RaidAccess, error) {
	ownerTier, err := store.FindOwnerPlanTier(ctx, channelID)
	if err != nil {
		return RaidAccess{}, err
	}
	planTier := "free"
	if ownerTier == "pro" {
		planTier = "pro"
	} else if ownerTier == "premium" {
		planTier = "premium"
	}
	canBanSession, canBanIndividual := RaidHistoryPermissions(planTier)
	return RaidAccess{PlanTier: planTier, CanBanSession: canBanSession, CanBanIndividual: canBanIndividual}, nil
}

// DefenseActionID mirrors defenseActionID(channelID, eventID, kind='ban').
func DefenseActionID(channelID, eventID string, kindArgs ...string) string {
	kind := "ban"
	if len(kindArgs) > 0 {
		kind = kindArgs[0]
	}
	return RaidIdentity(channelID, eventID, kind)
}

// FindRaidSessionAt mirrors findRaidSession(channelID, at).
func FindRaidSessionAt(ctx context.Context, store SessionStore, channelID string, atMs int64, wallNow time.Time) (*RaidSession, error) {
	session, err := store.FindRaidSessionAt(ctx, channelID, time.UnixMilli(atMs).UTC(), wallNow)
	if err != nil || session == nil {
		return nil, err
	}
	if atMs > session.CaptureUntil.UnixMilli() {
		return nil, nil
	}
	if session.EndedAt != nil && atMs >= session.EndedAt.UnixMilli() {
		return nil, nil
	}
	return session, nil
}

func minMillis(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// RecordRaidSession mirrors recordRaidSession(marker).
func RecordRaidSession(ctx context.Context, store SessionStore, clock Clock, marker RaidMarker) (*RaidSession, error) {
	id := RaidIdentity(marker.ChannelID, marker.EventID)
	hours := RaidRetentionHours(nil)
	expiresAtMs := marker.CreatedAt + int64(hours)*3600_000
	if expiresAtMs <= clockNow(clock).UnixMilli() {
		return nil, nil
	}
	markerAt := time.UnixMilli(marker.CreatedAt).UTC()
	next, err := store.FindNextSessionStart(ctx, marker.ChannelID, markerAt)
	if err != nil {
		return nil, err
	}
	setOnInsert := map[string]any{
		"channelID":       marker.ChannelID,
		"eventID":         marker.EventID,
		"raiderID":        marker.RaiderChannelID,
		"raiderLogin":     marker.RaiderChannelLogin,
		"raiderName":      marker.RaiderChannelName,
		"viewers":         float64(marker.RaidViewers),
		"startedAt":       markerAt,
		"captureUntil":    time.UnixMilli(marker.CreatedAt + QuietMs).UTC(),
		"retentionHours":  float64(hours),
		"expiresAt":       time.UnixMilli(expiresAtMs).UTC(),
		"backfillUntil":   clockNow(clock),
		"purgeAt":         time.UnixMilli(expiresAtMs + 3600_000).UTC(),
		"backfillCursor":  "",
		"backfillDone":    false,
		"manualRequestID": "",
	}
	if next != nil {
		setOnInsert["endedAt"] = next.StartedAt
	} else {
		setOnInsert["endedAt"] = nil
	}
	if err := store.InsertRaidSession(ctx, id, setOnInsert); err != nil {
		return nil, err
	}
	// Re-read after insertion to close concurrent, independently delivered raids.
	nextAfter, err := store.FindNextSessionStart(ctx, marker.ChannelID, markerAt)
	if err != nil {
		return nil, err
	}
	if nextAfter != nil {
		if err := store.SetSessionEndedAt(ctx, id, nextAfter.StartedAt); err != nil {
			return nil, err
		}
	}
	stored, err := store.FindRaidSessionByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return nil, errors.New("Invalid raid session projection data")
	}
	if err := store.RepairEarlierSessionEnds(ctx, marker.ChannelID, markerAt); err != nil {
		return nil, err
	}
	var nextStart *time.Time
	if nextAfter != nil {
		t := nextAfter.StartedAt
		nextStart = &t
	}
	followerPurge := time.UnixMilli(stored.StartedAt.UnixMilli() + 73*3600_000).UTC()
	if err := store.UpdateFollowersForSession(ctx, marker.ChannelID, markerAt, nextStart, id, followerPurge); err != nil {
		return nil, err
	}
	lastFollowedAt, err := store.FindLastFollowerFollowedAt(ctx, id)
	if err != nil {
		return nil, err
	}
	if lastFollowedAt != nil {
		capture := minMillis(stored.ExpiresAt.UnixMilli(), lastFollowedAt.UnixMilli()+QuietMs)
		if err := store.SetSessionCaptureUntilMax(ctx, id, time.UnixMilli(capture).UTC()); err != nil {
			return nil, err
		}
	}
	return store.FindRaidSessionByID(ctx, id)
}

func parseJSDateMs(value string) (int64, bool) {
	if value == "" {
		return 0, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, value); err == nil {
			return t.UnixMilli(), true
		}
	}
	return 0, false
}

// RecordRaidFollow mirrors recordRaidFollow(follow).
func RecordRaidFollow(ctx context.Context, store SessionStore, cache DefenseCache, clock Clock, follow RaidFollow) (*RaidSession, error) {
	atMs, ok := parseJSDateMs(follow.FollowedAt)
	if !ok || atMs > clockNow(clock).UnixMilli() {
		return nil, nil
	}
	session, err := FindRaidSessionAt(ctx, store, follow.ChannelID, atMs, clockNow(clock))
	if err != nil || session == nil {
		return nil, err
	}
	if session.ExpiresAt.UnixMilli() <= clockNow(clock).UnixMilli() {
		return nil, nil
	}
	id := RaidIdentity(follow.ChannelID, follow.EventID)
	setOnInsert := map[string]any{
		"channelID":          follow.ChannelID,
		"sessionID":          session.ID,
		"eventID":            follow.EventID,
		"userID":             follow.FollowerID,
		"login":              follow.FollowerLogin,
		"name":               follow.FollowerName,
		"followedAt":         time.UnixMilli(atMs).UTC(),
		"recordedAt":         clockNow(clock),
		"queuedRequestIDs":   []string{},
		"eligibleRequestIDs": []string{},
		"purgeAt":            time.UnixMilli(session.StartedAt.UnixMilli() + 73*3600_000).UTC(),
	}
	if err := store.UpsertFollower(ctx, id, setOnInsert); err != nil {
		return nil, err
	}
	capture := minMillis(session.ExpiresAt.UnixMilli(), atMs+QuietMs)
	if err := store.SetSessionCaptureUntilMax(ctx, session.ID, time.UnixMilli(capture).UTC()); err != nil {
		return nil, err
	}
	latest, err := FindRaidSessionAt(ctx, store, follow.ChannelID, atMs, clockNow(clock))
	if err != nil {
		return nil, err
	}
	if latest != nil && latest.ID != session.ID {
		purge := time.UnixMilli(latest.StartedAt.UnixMilli() + 73*3600_000).UTC()
		if err := store.ReassignFollowerSession(ctx, id, latest.ID, purge); err != nil {
			return nil, err
		}
	}
	resolved := latest
	if resolved == nil {
		resolved = session
	}
	state, err := GetFollowDefenseStatus(ctx, cache, follow.ChannelID)
	if err != nil {
		return nil, err
	}
	if state != nil && state.Mode == "attack" && state.ExpiresAt > clockNow(clock).UnixMilli() &&
		state.RaidSessionID == resolved.ID && state.RaidRequestID != "" {
		if err := store.AddEligibleRequest(ctx, id, resolved.ID, state.RaidRequestID); err != nil {
			return nil, err
		}
		if err := store.ActivateCompletedRequest(ctx, state.RaidRequestID, clockNow(clock)); err != nil {
			return nil, err
		}
	}
	return resolved, nil
}

func httpStatusError(status int, message string) error {
	return &HTTPError{Status: status, Message: message}
}

// RequestRaidBans mirrors requestRaidBans(...).
func RequestRaidBans(ctx context.Context, store SessionStore, cache DefenseCache, clock Clock, channelID, sessionID, actorID, requestID, userID string, includeFuture bool, origin string) (*RaidRequest, error) {
	if origin == "" {
		origin = "history"
	}
	now := clockNow(clock)
	session, err := store.FindRaidSessionForRequest(ctx, sessionID, channelID, now)
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, httpStatusError(404, "Raid session expired or not found")
	}
	settings, err := store.FindSettings(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if settings.EnabledIsFalse() || settings.AttackModeDisabled() {
		return nil, httpStatusError(409, "Enable Follow Defense and attack mode first")
	}
	if userID != "" {
		exists, err := store.ExistsFollowerInSession(ctx, sessionID, channelID, userID)
		if err != nil {
			return nil, err
		}
		if !exists {
			return nil, httpStatusError(404, "Follower not in this session")
		}
	}
	id := RaidIdentity(channelID, sessionID, requestID)
	state, err := GetFollowDefenseStatus(ctx, cache, channelID)
	if err != nil {
		return nil, err
	}
	prior, err := store.FindRequestByID(ctx, id)
	if err != nil {
		return nil, err
	}
	access, err := GetRaidHistoryAccess(ctx, store, channelID)
	if err != nil {
		return nil, err
	}
	if (origin == "history" && !access.CanBanSession) || (userID != "" && !access.CanBanIndividual) {
		if userID != "" {
			return nil, httpStatusError(403, "Pro is required to ban individual raid followers from history")
		}
		return nil, httpStatusError(403, "Premium is required to ban raid sessions from history")
	}
	if prior != nil {
		priorOrigin := prior.Origin
		if priorOrigin == "" {
			priorOrigin = "history"
		}
		if prior.UserID != userID || priorOrigin != origin {
			return nil, httpStatusError(409, "Request identity already used with different targets")
		}
	}
	now = clockNow(clock)
	live := false
	if userID == "" && includeFuture && session.EndedAt == nil &&
		session.CaptureUntil.UnixMilli() > now.UnixMilli() && state != nil && state.ExpiresAt != 0 &&
		state.RaidSessionID == sessionID {
		if access.CanBanSession {
			live = state.Mode != "normal"
		} else {
			live = state.Mode == "protection" || state.Mode == "attack"
		}
	}
	accepted := false
	if prior != nil && (prior.Status == "pending" || prior.Status == "active" || prior.Status == "completed") {
		accepted = true
	}
	if !access.CanBanSession && !accepted && !live {
		return nil, httpStatusError(409, "Free channels can activate raid attack mode only while live protection is active")
	}
	future := live
	if prior != nil {
		if prior.IncludeFuturePresent {
			future = prior.IncludeFuture
		}
	}
	now = clockNow(clock)
	expiresAt := now.Add(time.Hour)
	purgeAt := now.Add(7 * 24 * time.Hour)
	setOnInsert := map[string]any{
		"channelID":     channelID,
		"sessionID":     sessionID,
		"actorID":       actorID,
		"userID":        userID,
		"includeFuture": future,
		"origin":        origin,
		"requestedAt":   now,
		"expiresAt":     expiresAt,
		"purgeAt":       purgeAt,
		"lockedUntil":   time.UnixMilli(0).UTC(),
		"leaseToken":    "",
		"nextAttemptAt": time.UnixMilli(0).UTC(),
	}
	if future {
		setOnInsert["status"] = "authorizing"
	} else {
		setOnInsert["status"] = "pending"
	}
	if err := store.InsertRequest(ctx, id, setOnInsert); err != nil {
		return nil, err
	}
	request, err := store.FindRequestByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if request == nil {
		return nil, errors.New("Invalid raid moderation request data")
	}
	cancelledThrough, err := store.FindCancelledThrough(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if request.Status == "cancelled" || request.ExpiresAt.UnixMilli() <= clockNow(clock).UnixMilli() ||
		request.RequestedAt.UnixMilli() <= cancelledThrough {
		return nil, httpStatusError(409, "This request expired or was cancelled; confirm a new request")
	}
	if request.UserID != userID || request.IncludeFuture != future {
		return nil, httpStatusError(409, "Request identity already used with different targets")
	}
	if accepted {
		return request, nil
	}
	if userID == "" && future {
		if err := store.SetSessionManualRequest(ctx, sessionID, id); err != nil {
			return nil, err
		}
	}
	if userID == "" && future {
		requestedAtMs := request.RequestedAt.UnixMilli()
		stateDoc := &FollowDefenseState{
			Mode:                 "attack",
			ChannelID:            channelID,
			ChannelLogin:         "",
			ChannelName:          "",
			ModeStartedAt:        requestedAtMs,
			BurstStartedAt:       session.StartedAt.UnixMilli(),
			ExpiresAt:            requestedAtMs + int64(settings.SilentDurationSeconds())*1000,
			TriggeredBy:          "manual",
			LastTransitionReason: "manual_raid_session",
			LastUpdatedAt:        clockNow(clock).UnixMilli(),
			RaidSessionID:        sessionID,
			RaidRequestID:        id,
		}
		projected, err := ProjectFollowDefenseState(ctx, cache, channelID, StateMutation{Type: "session_attack", State: stateDoc})
		if err != nil {
			return nil, err
		}
		if projected.Changed {
			now2 := clockNow(clock)
			if err := store.AddEligibleRequestsToWindow(ctx, channelID, sessionID, request.RequestedAt, now2, id); err != nil {
				return nil, err
			}
		}
		if !projected.Changed && (projected.State == nil || projected.State.RaidRequestID != id ||
			projected.State.ExpiresAt <= clockNow(clock).UnixMilli()) {
			if !access.CanBanSession {
				if err := store.UpdateRequestStatus(ctx, id, "cancelled"); err != nil {
					return nil, err
				}
				return nil, httpStatusError(409, "Live protection ended before attack mode could be activated")
			}
			if err := store.SetRequestIncludeFuture(ctx, id, false); err != nil {
				return nil, err
			}
			request.IncludeFuture = false
		}
	}
	if request.Status == "authorizing" {
		if err := store.AuthorizeRequestToPending(ctx, id); err != nil {
			return nil, err
		}
		admitted, err := store.FindRequestByID(ctx, id)
		if err != nil {
			return nil, err
		}
		if admitted == nil || (admitted.Status != "pending" && admitted.Status != "active" && admitted.Status != "completed") {
			return nil, httpStatusError(409, "Attack activation expired or was cancelled; confirm a new request")
		}
		return admitted, nil
	}
	return request, nil
}

// EnqueueRaidSessionBan mirrors enqueueRaidSessionBan(follower, request).
func EnqueueRaidSessionBan(ctx context.Context, store SessionStore, clock Clock, follower RaidFollower, request RaidRequest) error {
	id := DefenseActionID(follower.ChannelID, request.ID+":"+follower.UserID, "ban")
	now := clockNow(clock)
	expiresAt := request.ExpiresAt
	if err := store.RetainControl(ctx, follower.ChannelID, expiresAt); err != nil {
		return err
	}
	setOnInsert := map[string]any{
		"_id":            id,
		"channelID":      follower.ChannelID,
		"eventID":        follower.EventID,
		"kind":           "ban",
		"followerID":     follower.UserID,
		"authorization":  "manual",
		"raidSessionID":  follower.SessionID,
		"raidFollowerID": follower.ID,
		"raidRequestID":  request.ID,
		"reason":         "DimaBot confirmed raid session moderation",
		"message":        "",
		"mode":           "attack",
		"followedAt":     follower.FollowedAt,
		"authorizedAt":   request.RequestedAt,
		"status":         "pending",
		"nextAttemptAt":  now,
		"lockedUntil":    time.UnixMilli(0).UTC(),
		"leaseToken":     "",
		"attempts":       0,
		"failures":       0,
		"lastStatus":     0,
		"lastMessage":    "",
		"completedAt":    nil,
		"expiresAt":      expiresAt,
		"purgeAt":        now.Add(7 * 24 * time.Hour),
		"auditPending":   false,
		"createdAt":      now,
	}
	return store.InsertAction(ctx, id, setOnInsert, map[string]any{"updatedAt": now})
}

// ProcessRaidModerationRequests mirrors processRaidModerationRequests().
func ProcessRaidModerationRequests(ctx context.Context, store SessionStore, cache DefenseCache, clock Clock) (int, error) {
	now := clockNow(clock)
	if err := store.ExpireRequests(ctx, now); err != nil {
		return 0, err
	}
	authorizing, err := store.FindStaleAuthorizing(ctx, now)
	if err != nil {
		return 0, err
	}
	if authorizing != nil {
		state, err := GetFollowDefenseStatus(ctx, cache, authorizing.ChannelID)
		if err != nil {
			return 0, err
		}
		activated := state != nil && state.RaidRequestID == authorizing.ID && state.Mode == "attack" &&
			state.ExpiresAt > clockNow(clock).UnixMilli()
		status := "cancelled"
		if activated {
			status = "pending"
		}
		if err := store.SetAuthorizingStatus(ctx, authorizing.ID, status); err != nil {
			return 0, err
		}
	}
	token := RandomUUID()
	request, err := store.FindAndLeaseModerationRequest(ctx, now, token)
	if err != nil {
		return 0, err
	}
	if request == nil {
		return 0, nil
	}
	admittedCount := 0
	bodyErr := func() error {
		settings, err := store.FindSettings(ctx, request.ChannelID)
		if err != nil {
			return err
		}
		cancelledThrough, err := store.FindCancelledThrough(ctx, request.ChannelID)
		if err != nil {
			return err
		}
		if request.RequestedAt.UnixMilli() <= cancelledThrough || settings.EnabledIsFalse() || settings.AttackModeDisabled() {
			return store.CancelRequestFenced(ctx, request.ID, token)
		}
		followers, err := store.FindModerationFollowers(ctx, *request)
		if err != nil {
			return err
		}
		for _, follower := range followers {
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			if err := EnqueueRaidSessionBan(ctx, store, clock, follower, *request); err != nil {
				return err
			}
			if err := store.MarkFollowerQueued(ctx, follower.ID, request.SessionID, request.ID); err != nil {
				return err
			}
		}
		admittedCount = len(followers)
		current, err := GetFollowDefenseStatus(ctx, cache, request.ChannelID)
		if err != nil {
			return err
		}
		ongoing := request.IncludeFuture && current != nil && current.RaidRequestID == request.ID &&
			current.ExpiresAt > clockNow(clock).UnixMilli() && current.Mode == "attack"
		status := "completed"
		if len(followers) == SessionBatch || ongoing {
			status = "active"
		}
		nextAttemptAt := clockNow(clock).Add(time.Second)
		if len(followers) == SessionBatch {
			nextAttemptAt = clockNow(clock)
		}
		return store.UpdateRequestStatusFenced(ctx, request.ID, token, status, nextAttemptAt)
	}()
	releaseCtx := ctx
	if ctx == nil {
		releaseCtx = context.Background()
	} else if ctx.Err() != nil {
		var cancel context.CancelFunc
		releaseCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
	}
	releaseErr := store.ReleaseRequestLease(releaseCtx, request.ID, token)
	if releaseErr != nil {
		return 0, releaseErr
	}
	if bodyErr != nil {
		return 0, bodyErr
	}
	return admittedCount, nil
}

func jsTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int8:
		return x != 0
	case int16:
		return x != 0
	case int32:
		return x != 0
	case int64:
		return x != 0
	case uint:
		return x != 0
	case uint8:
		return x != 0
	case uint16:
		return x != 0
	case uint32:
		return x != 0
	case uint64:
		return x != 0
	case float32:
		return x != 0 && !math.IsNaN(float64(x))
	case float64:
		return x != 0 && !math.IsNaN(x)
	default:
		return true
	}
}

func jsStringValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case int:
		return fmt.Sprintf("%d", x)
	case int8:
		return fmt.Sprintf("%d", x)
	case int16:
		return fmt.Sprintf("%d", x)
	case int32:
		return fmt.Sprintf("%d", x)
	case int64:
		return fmt.Sprintf("%d", x)
	case uint:
		return fmt.Sprintf("%d", x)
	case uint8:
		return fmt.Sprintf("%d", x)
	case uint16:
		return fmt.Sprintf("%d", x)
	case uint32:
		return fmt.Sprintf("%d", x)
	case uint64:
		return fmt.Sprintf("%d", x)
	case float32:
		return wire.FormatNumber(float64(x))
	case float64:
		return wire.FormatNumber(x)
	default:
		return fmt.Sprintf("%v", x)
	}
}

// BackfillRaidSession mirrors backfillRaidSession().
func BackfillRaidSession(ctx context.Context, store SessionStore, cache DefenseCache, clock Clock) (int, error) {
	now := clockNow(clock)
	session, err := store.FindSessionForBackfill(ctx, now)
	if err != nil || session == nil {
		return 0, err
	}
	events, err := store.FindBackfillEvents(ctx, session.ChannelID, session.StartedAt, session.BackfillUntil, session.BackfillCursor, SessionBatch)
	if err != nil {
		return 0, err
	}
	for _, event := range events {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
		}
		if !jsTruthy(event.UserID) {
			continue
		}
		follow := RaidFollow{
			EventID:       event.EventKey,
			ChannelID:     session.ChannelID,
			ChannelLogin:  "",
			ChannelName:   "",
			FollowerID:    jsStringValue(event.UserID),
			FollowerLogin: jsonStringOrEmpty(event.UserLogin),
			FollowerName:  jsonStringOrEmpty(event.UserName),
			FollowedAt:    wire.FormatISO(event.OccurredAt),
			ReceivedAt:    event.JournaledAt.UnixMilli(),
		}
		if _, err := RecordRaidFollow(ctx, store, cache, clock, follow); err != nil {
			return 0, err
		}
	}
	newCursor := session.BackfillCursor
	if len(events) > 0 {
		newCursor = events[len(events)-1].ID
	}
	done := len(events) < SessionBatch
	if err := store.SetSessionBackfillCursor(ctx, session.ID, session.BackfillCursor, newCursor, done); err != nil {
		return 0, err
	}
	return len(events), nil
}

// ApplyRaidSessionMarkerWithDeps mirrors applyRaidSessionMarker(marker) over
// explicit storage, cache and clock dependencies.
func ApplyRaidSessionMarkerWithDeps(ctx context.Context, store SessionStore, cache DefenseCache, clock Clock, marker RaidMarker) error {
	if marker.EventID == "" {
		return errors.New("Invalid raid identity")
	}
	if marker.CreatedAt > clockNow(clock).UnixMilli() {
		return nil
	}
	session, err := RecordRaidSession(ctx, store, clock, marker)
	if err != nil {
		return err
	}
	if err := ApplyDurableFollowDefenseRaidMarker(ctx, cache, marker, clockNow(clock)); err != nil {
		return err
	}
	if session == nil || marker.ExpiresAt <= clockNow(clock).UnixMilli() || session.EndedAt != nil {
		return nil
	}
	settings, err := store.FindSettings(ctx, marker.ChannelID)
	if err != nil {
		return err
	}
	current, err := GetFollowDefenseStatus(ctx, cache, marker.ChannelID)
	if err != nil {
		return err
	}
	if settings.EnabledIsFalse() {
		return nil
	}
	carry := settings.ResetOnNewRaidIsFalse() && settings.AttackModeNotFalse() &&
		current != nil && current.Mode == "attack" && current.ExpiresAt > clockNow(clock).UnixMilli()
	expiresAt := clockNow(clock).UnixMilli() + int64(settings.SilentDurationSeconds())*1000
	if carry {
		expiresAt = current.ExpiresAt
	}
	mode := "protection"
	triggeredBy := "threshold"
	reason := "raid_session_tracking"
	if carry {
		mode = "attack"
		triggeredBy = "manual"
		reason = "configured_raid_carryover"
	}
	raidStarted := marker.CreatedAt
	stateDoc := &FollowDefenseState{
		Mode:                 mode,
		ChannelID:            marker.ChannelID,
		ChannelLogin:         marker.ChannelLogin,
		ChannelName:          marker.ChannelName,
		ModeStartedAt:        marker.CreatedAt,
		BurstStartedAt:       marker.CreatedAt,
		ExpiresAt:            expiresAt,
		TriggeredBy:          triggeredBy,
		LastTransitionReason: reason,
		LastUpdatedAt:        clockNow(clock).UnixMilli(),
		RaidSessionID:        session.ID,
		RaidStartedAt:        &raidStarted,
	}
	projected, err := ProjectFollowDefenseState(ctx, cache, marker.ChannelID, StateMutation{Type: "raid", State: stateDoc})
	if err != nil {
		return err
	}
	if projected.State != nil && projected.State.RaidSessionID == session.ID &&
		projected.State.Mode == "attack" && projected.State.LastTransitionReason == "configured_raid_carryover" &&
		projected.State.ExpiresAt > clockNow(clock).UnixMilli() {
		if _, err := RequestRaidBans(ctx, store, cache, clock, marker.ChannelID, session.ID,
			"configured-raid-carryover", "carry:"+marker.EventID, "", true, "live"); err != nil {
			return err
		}
	}
	return nil
}

// ExtendRaidHistoryRetention mirrors extendRaidHistoryRetention().
func ExtendRaidHistoryRetention(ctx context.Context, store SessionStore, clock Clock) (int, error) {
	now := clockNow(clock)
	session, err := store.FindSessionForRetentionWiden(ctx, now)
	if err != nil || session == nil {
		return 0, err
	}
	expiresAt := time.UnixMilli(session.StartedAt.UnixMilli() + 72*3600_000).UTC()
	purgeAt := time.UnixMilli(expiresAt.UnixMilli() + 3600_000).UTC()
	if err := store.WidenFollowerPurge(ctx, session.ID, purgeAt); err != nil {
		return 0, err
	}
	if err := store.WidenSessionRetention(ctx, session.ID, expiresAt, purgeAt); err != nil {
		return 0, err
	}
	return 1, nil
}

// RunRaidSessionsTick mirrors runRaidSessionsTick(probe).
func RunRaidSessionsTick(ctx context.Context, store SessionStore, cache DefenseCache, clock Clock, probe bool) (TickResult, error) {
	retained, err := ExtendRaidHistoryRetention(ctx, store, clock)
	if err != nil {
		return TickResult{}, err
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return TickResult{}, err
		}
	}
	backfilled, err := BackfillRaidSession(ctx, store, cache, clock)
	if err != nil {
		return TickResult{}, err
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return TickResult{}, err
		}
	}
	admitted, err := ProcessRaidModerationRequests(ctx, store, cache, clock)
	if err != nil {
		return TickResult{}, err
	}
	events := retained + backfilled + admitted
	if !probe {
		return TickResult{Events: events, Ready: false}, nil
	}
	if backfilled == SessionBatch || admitted == SessionBatch {
		return TickResult{Events: events, Ready: true}, nil
	}
	now := clockNow(clock)
	ready := false
	if ok, err := store.ExistsSessionRetentionWiden(ctx, now); err != nil {
		return TickResult{}, err
	} else if ok {
		ready = true
	}
	if !ready {
		if ok, err := store.ExistsSessionBackfill(ctx, now); err != nil {
			return TickResult{}, err
		} else if ok {
			ready = true
		}
	}
	if !ready {
		if ok, err := store.ExistsReadyAuthorizing(ctx, now); err != nil {
			return TickResult{}, err
		} else if ok {
			ready = true
		}
	}
	if !ready {
		if ok, err := store.ExistsReadyModerationRequest(ctx, now); err != nil {
			return TickResult{}, err
		} else if ok {
			ready = true
		}
	}
	return TickResult{Events: events, Ready: ready}, nil
}

func markerMillis(raw bson.M, key string) int64 {
	value := doc.Get(raw, key)
	switch typed := value.(type) {
	case time.Time:
		return typed.UnixMilli()
	case *time.Time:
		if typed != nil {
			return typed.UnixMilli()
		}
		return 0
	case bson.DateTime:
		return typed.Time().UnixMilli()
	}
	return doc.Int(value)
}

// MarkerFromMap parses a domain-event raid marker document into RaidMarker.
func MarkerFromMap(raw bson.M) RaidMarker {
	if raw == nil {
		return RaidMarker{}
	}
	return RaidMarker{
		ChannelID:          doc.String(raw, "channelID"),
		ChannelLogin:       doc.String(raw, "channelLogin"),
		ChannelName:        doc.String(raw, "channelName"),
		RaiderChannelID:    doc.String(raw, "raiderChannelID"),
		RaiderChannelLogin: doc.String(raw, "raiderChannelLogin"),
		RaiderChannelName:  doc.String(raw, "raiderChannelName"),
		RaidViewers:        doc.Int(raw, "raidViewers"),
		CreatedAt:          markerMillis(raw, "createdAt"),
		ExpiresAt:          markerMillis(raw, "expiresAt"),
		EventID:            doc.String(raw, "eventID"),
	}
}

// FollowDefenseCancelledThrough mirrors followDefenseCancelledThrough(channelID).
func FollowDefenseCancelledThrough(ctx context.Context, store SessionStore, channelID string) (int64, error) {
	return store.FindCancelledThrough(ctx, channelID)
}

// ApplyRaidSessionMarkerEnv is the shared environment-backed entrypoint used
// by domain-event consumers.
func ApplyRaidSessionMarkerEnv(ctx context.Context, env *platform.Env, marker RaidMarker) error {
	if env == nil {
		return errors.New("raid sessions: missing environment")
	}
	if env.Mongo == nil {
		return errors.New("raid sessions: Mongo client is not configured")
	}
	db, err := env.Mongo.Database(ctx, "raid-sessions")
	if err != nil {
		return err
	}
	if db == nil {
		return errors.New("raid sessions: Mongo database is not available")
	}
	if env.Cache == nil {
		return errors.New("raid sessions: cache client is not configured")
	}
	client, err := env.Cache.Client(ctx, "raid-sessions")
	if err != nil {
		return err
	}
	if client == nil {
		return errors.New("raid sessions: cache client is nil")
	}
	store := NewMongoSessionStore(db)
	cache := NewRedisDefenseCache(client)
	return ApplyRaidSessionMarkerWithDeps(ctx, store, cache, env.Clock, marker)
}

// ApplyRaidSessionMarker is the shared environment-backed entry point for the
// follow-defense domain-event consumer. It accepts the marker struct or a raw
// marker document.
func ApplyRaidSessionMarker(ctx context.Context, env *platform.Env, marker any) error {
	switch m := marker.(type) {
	case RaidMarker:
		return ApplyRaidSessionMarkerEnv(ctx, env, m)
	case *RaidMarker:
		if m == nil {
			return errors.New("Invalid raid identity")
		}
		return ApplyRaidSessionMarkerEnv(ctx, env, *m)
	case bson.M:
		return ApplyRaidSessionMarkerEnv(ctx, env, MarkerFromMap(m))
	case map[string]any:
		return ApplyRaidSessionMarkerEnv(ctx, env, MarkerFromMap(bson.M(m)))
	case bson.D:
		return ApplyRaidSessionMarkerEnv(ctx, env, MarkerFromMap(doc.Map(m)))
	case bson.Raw:
		var raw bson.M
		if err := bson.Unmarshal([]byte(m), &raw); err != nil {
			return err
		}
		return ApplyRaidSessionMarkerEnv(ctx, env, MarkerFromMap(raw))
	default:
		return fmt.Errorf("Invalid raid marker type %T", marker)
	}
}

// ApplyRaidSessionMarkerMapEnv parses a marker map and applies it.
func ApplyRaidSessionMarkerMapEnv(ctx context.Context, env *platform.Env, raw bson.M) error {
	return ApplyRaidSessionMarkerEnv(ctx, env, MarkerFromMap(raw))
}
