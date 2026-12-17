package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("follow-defense-actions", defenseCheckFollowDefenseActions) }

func defenseSeedControl(ctx context.Context, s *lab.Suite, id string, pendingUntil, nextAllowedAt, lastServedAt, cancelledThrough, lockedUntil time.Time, leaseToken string) error {
	_, err := s.DB.Collection("follow_defense_controls").InsertOne(ctx, bson.M{
		"_id":              id,
		"cancelledThrough": cancelledThrough,
		"pendingUntil":     pendingUntil,
		"nextAllowedAt":    nextAllowedAt,
		"lastServedAt":     lastServedAt,
		"ratePerSecond":    5.0,
		"successStreak":    0,
		"lockedUntil":      lockedUntil,
		"leaseToken":       leaseToken,
	})
	return err
}

func defenseSeedAction(ctx context.Context, s *lab.Suite, doc bson.M) error {
	_, err := s.DB.Collection("follow_defense_actions").InsertOne(ctx, doc)
	return err
}

func defenseCheckFollowDefenseActions(ctx context.Context, s *lab.Suite) error {
	d := defenseCase{ctx, s}
	epoch := time.UnixMilli(0).UTC()
	now := time.Now().UTC().Truncate(time.Millisecond)

	const (
		chAudit  = "fda-audit-401"
		chProt   = "fda-prot-402"
		chFence  = "fda-fence-403"
		chRaid   = "fda-raid-404"
		chExecA  = "fda-exec-405"
		chExecB  = "fda-exec-406"
		chLimitX = "fda-limx-407"
		chLimitY = "fda-limy-408"
	)

	// 1. Live @executor lock must not be stolen, pending/expired actions stay untouched,
	// while reconcileFollowDefenseActionLogs still reconciles auditPending=true ban logs.
	liveLockUntil := now.Add(5 * time.Minute)
	if err := defenseSeedControl(ctx, s, "@executor", epoch, epoch, epoch, epoch, liveLockUntil, "live-exec-lease"); err != nil {
		return err
	}
	auditID := defenseActionID(chAudit, "ev-audit-1", "ban")
	expPendingID := defenseActionID(chAudit, "ev-exp-pend", "ban")
	expDeadProcID := defenseActionID(chAudit, "ev-exp-dead", "ban")
	expLiveProcID := defenseActionID(chAudit, "ev-exp-live", "ban")
	if err := defenseSeedAction(ctx, s, bson.M{
		"_id": auditID, "channelID": chAudit, "eventID": "ev-audit-1", "kind": "ban", "followerID": "u-audit",
		"authorization": "automatic", "mode": "attack", "reason": "attack",
		"authorizedAt": now.Add(-2 * time.Minute), "followedAt": now.Add(-2 * time.Minute),
		"status": "succeeded", "nextAttemptAt": epoch, "lockedUntil": epoch, "leaseToken": "",
		"attempts": 1, "failures": 0, "lastStatus": 200, "lastMessage": "Success",
		"completedAt": now.Add(-time.Minute), "expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay),
		"auditPending": true, "createdAt": now.Add(-2 * time.Minute), "updatedAt": now.Add(-time.Minute),
	}); err != nil {
		return err
	}
	if _, err := s.DB.Collection("follow_attack_logs").InsertOne(ctx, bson.M{
		"targetChannelID": chAudit, "modeTriggered": "attack", "triggeredBy": "threshold",
		"totalFollows": 1, "velocity": 1, "durationSeconds": 10, "isRaid": false, "isHateRaid": false,
		"trackedFollows": bson.A{bson.M{
			"followerID": "u-audit", "followerLogin": "audit_user", "followerName": "AuditUser",
			"followedAt": now.Add(-2 * time.Minute), "eventID": "ev-audit-1", "banned": false,
		}},
		"createdAt": now.Add(-time.Minute), "updatedAt": now.Add(-time.Minute),
	}); err != nil {
		return err
	}
	if err := defenseSeedAction(ctx, s, bson.M{
		"_id": expPendingID, "channelID": chAudit, "eventID": "ev-exp-pend", "kind": "ban", "followerID": "u-exp1",
		"authorization": "automatic", "mode": "attack", "reason": "attack",
		"authorizedAt": now.Add(-2 * time.Hour), "followedAt": now.Add(-2 * time.Hour),
		"status": "pending", "nextAttemptAt": epoch, "lockedUntil": epoch, "leaseToken": "",
		"attempts": 0, "failures": 0, "lastStatus": 0, "lastMessage": "", "completedAt": nil,
		"expiresAt": now.Add(-time.Minute), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
		"createdAt": now.Add(-2 * time.Hour), "updatedAt": now.Add(-2 * time.Hour),
	}); err != nil {
		return err
	}

	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("once under live executor lock: %w", err)
	}
	if err := errors.Join(
		d.count("follow_defense_controls", bson.M{"_id": "@executor", "leaseToken": "live-exec-lease", "lockedUntil": liveLockUntil}, 1),
		d.count("follow_defense_actions", bson.M{"_id": expPendingID, "status": "pending"}, 1),
		d.count("follow_defense_actions", bson.M{"_id": auditID, "auditPending": false}, 1),
		d.count("follow_attack_logs", bson.M{
			"targetChannelID": chAudit, "trackedFollows.0.eventID": "ev-audit-1",
			"trackedFollows.0.banned": true, "trackedFollows.0.banStatus": 200, "trackedFollows.0.banMessage": "Success",
		}, 1),
	); err != nil {
		return fmt.Errorf("live executor lock and audit reconciliation: %w", err)
	}

	// 2. Expire @executor lock; verify bulk expiry (expired pending + expired-lease processing vs live-lease processing)
	// and pre-execution cancellations (legacy protection ban, cancelledThrough fence, active raid session) with zero HTTP.
	if _, err := s.DB.Collection("follow_defense_controls").UpdateOne(ctx, bson.M{"_id": "@executor"}, bson.M{
		"$set": bson.M{"lockedUntil": now.Add(-5 * time.Second), "nextAllowedAt": epoch},
	}); err != nil {
		return err
	}
	if err := defenseSeedAction(ctx, s, bson.M{
		"_id": expDeadProcID, "channelID": chAudit, "eventID": "ev-exp-dead", "kind": "ban", "followerID": "u-exp2",
		"authorization": "automatic", "mode": "attack", "reason": "attack",
		"authorizedAt": now.Add(-2 * time.Hour), "followedAt": now.Add(-2 * time.Hour),
		"status": "processing", "nextAttemptAt": epoch, "lockedUntil": now.Add(-10 * time.Second), "leaseToken": "dead-lease",
		"attempts": 1, "failures": 0, "completedAt": nil,
		"expiresAt": now.Add(-time.Minute), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
		"createdAt": now.Add(-2 * time.Hour), "updatedAt": now.Add(-2 * time.Hour),
	}); err != nil {
		return err
	}
	if err := defenseSeedAction(ctx, s, bson.M{
		"_id": expLiveProcID, "channelID": chAudit, "eventID": "ev-exp-live", "kind": "ban", "followerID": "u-exp3",
		"authorization": "automatic", "mode": "attack", "reason": "attack",
		"authorizedAt": now.Add(-2 * time.Hour), "followedAt": now.Add(-2 * time.Hour),
		"status": "processing", "nextAttemptAt": epoch, "lockedUntil": now.Add(5 * time.Minute), "leaseToken": "still-alive",
		"attempts": 1, "failures": 0, "completedAt": nil,
		"expiresAt": now.Add(-time.Minute), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
		"createdAt": now.Add(-2 * time.Hour), "updatedAt": now.Add(-2 * time.Hour),
	}); err != nil {
		return err
	}

	// Three separate channels so each --once pass cancels one without waiting for channel nextAllowedAt.
	protID := defenseActionID(chProt, "ev-prot-ban", "ban")
	fenceID := defenseActionID(chFence, "ev-fenced-ban", "ban")
	raidID := defenseActionID(chRaid, "ev-raid-ban", "ban")
	if err := defenseSeedControl(ctx, s, chProt, now.Add(time.Hour), epoch, now.Add(-3*time.Minute), epoch, epoch, ""); err != nil {
		return err
	}
	if err := defenseSeedControl(ctx, s, chFence, now.Add(time.Hour), epoch, now.Add(-2*time.Minute), now.Add(time.Minute), epoch, ""); err != nil {
		return err
	}
	if err := defenseSeedControl(ctx, s, chRaid, now.Add(time.Hour), epoch, now.Add(-1*time.Minute), epoch, epoch, ""); err != nil {
		return err
	}
	if _, err := s.DB.Collection("raid_sessions").InsertOne(ctx, bson.M{
		"_id": "raid-sess-1", "channelID": chRaid, "eventID": "raid-ev-1", "raiderID": "raider-1",
		"startedAt": now.Add(-5 * time.Minute), "endedAt": nil, "captureUntil": now.Add(5 * time.Minute),
		"retentionHours": 72, "expiresAt": now.Add(72 * time.Hour), "purgeAt": now.Add(73 * time.Hour),
		"backfillUntil": now.Add(10 * time.Minute), "backfillCursor": "", "backfillDone": true,
	}); err != nil {
		return err
	}
	for _, act := range []bson.M{
		{
			"_id": protID, "channelID": chProt, "eventID": "ev-prot-ban", "kind": "ban", "followerID": "u-prot",
			"authorization": "automatic", "mode": "protection", "reason": "legacy protection ban",
			"authorizedAt": now.Add(-5 * time.Second), "followedAt": now.Add(-5 * time.Second),
			"status": "pending", "nextAttemptAt": epoch, "lockedUntil": epoch, "leaseToken": "",
			"attempts": 0, "failures": 0, "completedAt": nil,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
			"createdAt": now.Add(-5 * time.Second), "updatedAt": now.Add(-5 * time.Second),
		},
		{
			"_id": fenceID, "channelID": chFence, "eventID": "ev-fenced-ban", "kind": "ban", "followerID": "u-fence",
			"authorization": "automatic", "mode": "attack", "reason": "fenced by reset",
			"authorizedAt": now.Add(-5 * time.Second), "followedAt": now.Add(-5 * time.Second),
			"status": "pending", "nextAttemptAt": epoch, "lockedUntil": epoch, "leaseToken": "",
			"attempts": 0, "failures": 0, "completedAt": nil,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
			"createdAt": now.Add(-5 * time.Second), "updatedAt": now.Add(-5 * time.Second),
		},
		{
			"_id": raidID, "channelID": chRaid, "eventID": "ev-raid-ban", "kind": "ban", "followerID": "u-raid",
			"authorization": "automatic", "mode": "attack", "reason": "auto ban during raid",
			"authorizedAt": now.Add(-5 * time.Second), "followedAt": now.Add(-5 * time.Second),
			"status": "pending", "nextAttemptAt": epoch, "lockedUntil": epoch, "leaseToken": "",
			"attempts": 0, "failures": 0, "completedAt": nil,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
			"createdAt": now.Add(-5 * time.Second), "updatedAt": now.Add(-5 * time.Second),
		},
	} {
		if err := defenseSeedAction(ctx, s, act); err != nil {
			return err
		}
	}

	for i := 0; i < 3; i++ {
		if err := s.Once(ctx); err != nil {
			return fmt.Errorf("once pre-exec cancel pass %d: %w", i+1, err)
		}
	}
	if err := errors.Join(
		d.count("follow_defense_actions", bson.M{"_id": expPendingID, "status": "expired", "completedAt": bson.M{"$type": "date"}}, 1),
		d.count("follow_defense_actions", bson.M{"_id": expDeadProcID, "status": "expired", "completedAt": bson.M{"$type": "date"}}, 1),
		d.count("follow_defense_actions", bson.M{"_id": expLiveProcID, "status": "processing", "leaseToken": "still-alive"}, 1),
		d.count("follow_defense_actions", bson.M{"_id": protID, "status": "cancelled", "completedAt": bson.M{"$type": "date"}}, 1),
		d.count("follow_defense_actions", bson.M{"_id": fenceID, "status": "cancelled", "completedAt": bson.M{"$type": "date"}}, 1),
		d.count("follow_defense_actions", bson.M{"_id": raidID, "status": "cancelled", "completedAt": bson.M{"$type": "date"}}, 1),
		d.count("follow_defense_controls", bson.M{"_id": "@executor", "leaseToken": "", "lockedUntil": bson.M{"$lte": now}}, 1),
		d.index("follow_defense_actions", "purgeAt", false, true),
		d.index("follow_defense_actions", "channelID status nextAttemptAt createdAt", false, false),
		d.index("follow_defense_actions", "status expiresAt", false, false),
		d.index("follow_defense_actions", "auditPending", false, false),
		d.index("follow_defense_controls", "nextAllowedAt lastServedAt", false, false),
		d.noTTLIndex("follow_defense_controls"),
	); err != nil {
		return fmt.Errorf("expiry, cancellation and index checks: %w", err)
	}

	// 3. Injected HTTP provider: ban execution (bot token + moderator_id=698614112 + multibyte reason),
	// already-banned 400 -> succeeded, other 400 -> failed, announcement -> chat/messages,
	// expired processing lease takeover + 503 backoff -> 8th-failure terminal, 429 endpoint vs global pacing.
	if err := s.Reset(ctx); err != nil {
		return err
	}
	now = time.Now().UTC().Truncate(time.Millisecond)
	if err := s.Redis.HSet(ctx, "accounts:twitch:"+defenseBotID+":data",
		"id", defenseBotID, "name", "domdimabot",
		"access_token", "fixture-bot-token",
		"expires_at", strconv.FormatInt(now.Add(2*time.Hour).Unix(), 10),
		"has_permissions", "true", "actived", "true",
	).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "app:twitch:token", "fixture-app-token", time.Hour).Err(); err != nil {
		return err
	}
	if err := defenseSeedControl(ctx, s, chExecA, now.Add(time.Hour), epoch, epoch, epoch, epoch, ""); err != nil {
		return err
	}
	if err := defenseSeedControl(ctx, s, chExecB, now.Add(time.Hour), epoch, epoch.Add(time.Second), epoch, epoch, ""); err != nil {
		return err
	}

	banOKID := defenseActionID(chExecA, "ev-ok", "ban")
	banDupID := defenseActionID(chExecA, "ev-dup", "ban")
	banBadID := defenseActionID(chExecA, "ev-bad400", "ban")
	annID := defenseActionID(chExecA, "ev-ann", "announcement")
	retryID := defenseActionID(chExecB, "ev-retry503", "ban")

	if _, err := s.DB.Collection("follow_attack_logs").InsertOne(ctx, bson.M{
		"targetChannelID": chExecA, "modeTriggered": "attack", "triggeredBy": "threshold",
		"totalFollows": 1, "trackedFollows": bson.A{bson.M{
			"followerID": "u-ok", "followerLogin": "bot1", "followerName": "Bot1",
			"followedAt": now.Add(-10 * time.Second), "eventID": "ev-ok", "banned": false,
		}},
		"createdAt": now.Add(-5 * time.Second), "updatedAt": now.Add(-5 * time.Second),
	}); err != nil {
		return err
	}

	const multibyteReason = "Ola de bots 🚨日本語"
	const multibyteAnn = "🚨 ¡Modo ataque activado! 日本語"
	for _, act := range []bson.M{
		{
			"_id": banOKID, "channelID": chExecA, "eventID": "ev-ok", "kind": "ban", "followerID": "u-ok",
			"authorization": "automatic", "mode": "attack", "reason": multibyteReason,
			"authorizedAt": now.Add(-10 * time.Second), "followedAt": now.Add(-10 * time.Second),
			"status": "pending", "nextAttemptAt": epoch, "lockedUntil": epoch, "leaseToken": "",
			"attempts": 0, "failures": 0, "completedAt": nil,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
			"createdAt": now.Add(-40 * time.Second), "updatedAt": now.Add(-40 * time.Second),
		},
		{
			"_id": banDupID, "channelID": chExecA, "eventID": "ev-dup", "kind": "ban", "followerID": "u-dup",
			"authorization": "automatic", "mode": "attack", "reason": "dup",
			"authorizedAt": now.Add(-10 * time.Second), "followedAt": now.Add(-10 * time.Second),
			"status": "pending", "nextAttemptAt": epoch, "lockedUntil": epoch, "leaseToken": "",
			"attempts": 0, "failures": 0, "completedAt": nil,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
			"createdAt": now.Add(-30 * time.Second), "updatedAt": now.Add(-30 * time.Second),
		},
		{
			"_id": banBadID, "channelID": chExecA, "eventID": "ev-bad400", "kind": "ban", "followerID": "u-bad400",
			"authorization": "automatic", "mode": "attack", "reason": "bad",
			"authorizedAt": now.Add(-10 * time.Second), "followedAt": now.Add(-10 * time.Second),
			"status": "pending", "nextAttemptAt": epoch, "lockedUntil": epoch, "leaseToken": "",
			"attempts": 0, "failures": 0, "completedAt": nil,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
			"createdAt": now.Add(-20 * time.Second), "updatedAt": now.Add(-20 * time.Second),
		},
		{
			"_id": annID, "channelID": chExecA, "eventID": "ev-ann", "kind": "announcement", "followerID": "",
			"authorization": "automatic", "mode": "attack", "message": multibyteAnn,
			"authorizedAt": now.Add(-10 * time.Second), "status": "pending", "nextAttemptAt": epoch,
			"lockedUntil": epoch, "leaseToken": "", "attempts": 0, "failures": 0, "completedAt": nil,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
			"createdAt": now.Add(-10 * time.Second), "updatedAt": now.Add(-10 * time.Second),
		},
		// Expired processing lease with failures=6: first 503 -> pending (failures=7), second 503 -> terminal failed (failures=8).
		{
			"_id": retryID, "channelID": chExecB, "eventID": "ev-retry503", "kind": "ban", "followerID": "u-retry503",
			"authorization": "automatic", "mode": "attack", "reason": "retry",
			"authorizedAt": now.Add(-10 * time.Second), "followedAt": now.Add(-10 * time.Second),
			"status": "processing", "nextAttemptAt": epoch, "lockedUntil": now.Add(-5 * time.Second), "leaseToken": "crashed-worker",
			"attempts": 6, "failures": 6, "completedAt": nil,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
			"createdAt": now.Add(-5 * time.Second), "updatedAt": now.Add(-5 * time.Second),
		},
	} {
		if err := defenseSeedAction(ctx, s, act); err != nil {
			return err
		}
	}

	var (
		mu       sync.Mutex
		banCalls = map[string]int{}
		annCalls int
		httpErrs []error
	)
	resetUnix := strconv.FormatInt(now.Add(60*time.Second).Unix(), 10)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Host != "api.twitch.tv" {
			httpErrs = append(httpErrs, fmt.Errorf("unexpected host %s", r.Host))
			defenseWriteJSON(w, http.StatusNotFound, nil, nil)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/helix/moderation/bans":
			if r.Header.Get("Authorization") != "Bearer fixture-bot-token" || r.Header.Get("Client-Id") != defenseClientID {
				httpErrs = append(httpErrs, errors.New("ban must use bot token and Client-Id"))
			}
			if r.URL.Query().Get("moderator_id") != defenseBotID {
				httpErrs = append(httpErrs, fmt.Errorf("ban moderator_id must be %s, got %q", defenseBotID, r.URL.Query().Get("moderator_id")))
			}
			var body struct {
				Data struct {
					UserID string `json:"user_id"`
					Reason string `json:"reason"`
				} `json:"data"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				httpErrs = append(httpErrs, err)
				defenseWriteJSON(w, http.StatusBadRequest, nil, nil)
				return
			}
			banCalls[body.Data.UserID]++
			hdr := map[string]string{"Ratelimit-Remaining": "790", "Ratelimit-Reset": resetUnix}
			switch body.Data.UserID {
			case "u-ok":
				if body.Data.Reason != multibyteReason {
					httpErrs = append(httpErrs, fmt.Errorf("multibyte ban reason corrupted: got %q", body.Data.Reason))
				}
				defenseWriteJSON(w, http.StatusOK, hdr, map[string]any{
					"data": []map[string]any{{"broadcaster_id": chExecA, "moderator_id": defenseBotID, "user_id": "u-ok", "created_at": now.Format(time.RFC3339)}},
				})
			case "u-dup":
				defenseWriteJSON(w, http.StatusBadRequest, hdr, map[string]any{
					"error": "Bad Request", "status": 400, "message": "The user specified in the user_id field is already banned.",
				})
			case "u-bad400":
				defenseWriteJSON(w, http.StatusBadRequest, hdr, map[string]any{
					"error": "Bad Request", "status": 400, "message": "Unable to tell if already banned",
				})
			case "u-retry503":
				defenseWriteJSON(w, http.StatusServiceUnavailable, nil, map[string]any{
					"error": "Service Unavailable", "status": 503, "message": "upstream 503",
				})
			case "u-limx":
				defenseWriteJSON(w, http.StatusTooManyRequests, map[string]string{
					"Ratelimit-Remaining": "700",
					"Ratelimit-Reset":     strconv.FormatInt(time.Now().UTC().Add(60*time.Second).Unix(), 10),
				}, map[string]any{"error": "Too Many Requests", "status": 429, "message": "endpoint limited"})
			case "u-limy":
				defenseWriteJSON(w, http.StatusTooManyRequests, map[string]string{
					"Ratelimit-Remaining": "0",
					"Retry-After":         "60",
				}, map[string]any{"error": "Too Many Requests", "status": 429, "message": "global bucket exhausted"})
			default:
				httpErrs = append(httpErrs, fmt.Errorf("unexpected ban user %q", body.Data.UserID))
				defenseWriteJSON(w, http.StatusNotFound, nil, nil)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/helix/chat/messages":
			if r.Header.Get("Authorization") != "Bearer fixture-app-token" || r.Header.Get("Client-Id") != defenseClientID {
				httpErrs = append(httpErrs, errors.New("announcement must use app token and Client-Id"))
			}
			var body struct {
				BroadcasterID string `json:"broadcaster_id"`
				SenderID      string `json:"sender_id"`
				Message       string `json:"message"`
				ForSourceOnly bool   `json:"for_source_only"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				httpErrs = append(httpErrs, err)
				defenseWriteJSON(w, http.StatusBadRequest, nil, nil)
				return
			}
			if body.SenderID != defenseBotID || !body.ForSourceOnly || body.Message != multibyteAnn {
				httpErrs = append(httpErrs, fmt.Errorf("announcement body mismatch: %+v", body))
			}
			annCalls++
			defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
				"data": []map[string]any{{"message_id": "ann-msg-1", "is_sent": true}},
			})
		default:
			httpErrs = append(httpErrs, fmt.Errorf("unexpected request %s %s", r.Method, r.URL.Path))
			defenseWriteJSON(w, http.StatusNotFound, nil, nil)
		}
	})

	vars := map[string]string{"CLIENT_ID": defenseClientID}
	clearPacing := func() error {
		_, err := s.DB.Collection("follow_defense_controls").UpdateMany(ctx, bson.M{}, bson.M{"$set": bson.M{"nextAllowedAt": epoch}})
		return err
	}

	// Execute all 5 actions (A has 4, B has 1; round-robin drains across both channels).
	for i := 0; i < 5; i++ {
		if err := clearPacing(); err != nil {
			return err
		}
		if err := s.Injected(ctx, vars, handler); err != nil {
			return fmt.Errorf("injected action pass %d: %w", i+1, err)
		}
	}

	// Verify 503 retry #7 backed off nextAttemptAt into the future before winding it back for attempt #8.
	var retryDoc struct {
		Status        string    `bson:"status"`
		Attempts      int       `bson:"attempts"`
		Failures      int       `bson:"failures"`
		NextAttemptAt time.Time `bson:"nextAttemptAt"`
	}
	if err := d.findOne("follow_defense_actions", bson.M{"_id": retryID}, &retryDoc); err != nil {
		return err
	}
	if retryDoc.Status != "pending" || retryDoc.Attempts != 7 || retryDoc.Failures != 7 || retryDoc.NextAttemptAt.Before(now.Add(30*time.Second)) {
		return fmt.Errorf("expected 503 attempt 7 pending with backoff, got %+v", retryDoc)
	}

	// Wind retryID due and run attempt #8 -> terminal failed!
	if _, err := s.DB.Collection("follow_defense_actions").UpdateOne(ctx, bson.M{"_id": retryID}, bson.M{"$set": bson.M{"nextAttemptAt": epoch}}); err != nil {
		return err
	}
	if err := clearPacing(); err != nil {
		return err
	}
	if err := s.Injected(ctx, vars, handler); err != nil {
		return fmt.Errorf("injected action 8th failure pass: %w", err)
	}

	if err := errors.Join(
		d.count("follow_defense_actions", bson.M{"_id": banOKID, "status": "succeeded", "attempts": 1, "lastStatus": 200, "auditPending": false, "completedAt": bson.M{"$type": "date"}}, 1),
		d.count("follow_attack_logs", bson.M{"targetChannelID": chExecA, "trackedFollows.0.eventID": "ev-ok", "trackedFollows.0.banned": true, "trackedFollows.0.banStatus": 200}, 1),
		d.count("follow_defense_actions", bson.M{"_id": banDupID, "status": "succeeded", "lastStatus": 400, "failures": 0}, 1),
		d.count("follow_defense_actions", bson.M{"_id": banBadID, "status": "failed", "lastStatus": 400, "failures": 1, "completedAt": bson.M{"$type": "date"}}, 1),
		d.count("follow_defense_actions", bson.M{"_id": annID, "status": "succeeded", "auditPending": false, "completedAt": bson.M{"$type": "date"}}, 1),
		d.count("follow_defense_actions", bson.M{"_id": retryID, "status": "failed", "attempts": 8, "failures": 8, "completedAt": bson.M{"$type": "date"}}, 1),
	); err != nil {
		return fmt.Errorf("injected execution assertions: %w", err)
	}

	// 4. 429 endpoint-specific throttle isolates chLimitX without blocking chLimitY,
	// then 429 global throttle halves and pauses @executor so a follow-up pass makes zero HTTP calls.
	if err := clearPacing(); err != nil {
		return err
	}
	if _, err := s.DB.Collection("follow_defense_controls").UpdateOne(ctx, bson.M{"_id": "@executor"}, bson.M{
		"$set": bson.M{"ratePerSecond": 5.0, "successStreak": 0, "nextAllowedAt": epoch},
	}); err != nil {
		return err
	}
	if err := defenseSeedControl(ctx, s, chLimitX, now.Add(time.Hour), epoch, epoch, epoch, epoch, ""); err != nil {
		return err
	}
	if err := defenseSeedControl(ctx, s, chLimitY, now.Add(time.Hour), epoch, epoch.Add(time.Second), epoch, epoch, ""); err != nil {
		return err
	}
	limXID := defenseActionID(chLimitX, "ev-limx", "ban")
	limYID := defenseActionID(chLimitY, "ev-limy", "ban")
	for _, act := range []bson.M{
		{
			"_id": limXID, "channelID": chLimitX, "eventID": "ev-limx", "kind": "ban", "followerID": "u-limx",
			"authorization": "automatic", "mode": "attack", "reason": "rate-x",
			"authorizedAt": now, "followedAt": now, "status": "pending", "nextAttemptAt": epoch,
			"lockedUntil": epoch, "leaseToken": "", "attempts": 0, "failures": 0, "completedAt": nil,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
			"createdAt": now, "updatedAt": now,
		},
		{
			"_id": limYID, "channelID": chLimitY, "eventID": "ev-limy", "kind": "ban", "followerID": "u-limy",
			"authorization": "automatic", "mode": "attack", "reason": "rate-y",
			"authorizedAt": now, "followedAt": now, "status": "pending", "nextAttemptAt": epoch,
			"lockedUntil": epoch, "leaseToken": "", "attempts": 0, "failures": 0, "completedAt": nil,
			"expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * defenseDay), "auditPending": false,
			"createdAt": now, "updatedAt": now,
		},
	} {
		if err := defenseSeedAction(ctx, s, act); err != nil {
			return err
		}
	}

	// Pass 4a: chLimitX hits endpoint-specific 429 (remaining=700 > 20).
	if err := s.Injected(ctx, vars, handler); err != nil {
		return fmt.Errorf("injected 429 endpoint pass: %w", err)
	}
	var ctrlX, ctrlExec struct {
		RatePerSecond float64   `bson:"ratePerSecond"`
		NextAllowedAt time.Time `bson:"nextAllowedAt"`
	}
	if err := d.findOne("follow_defense_controls", bson.M{"_id": chLimitX}, &ctrlX); err != nil {
		return err
	}
	if err := d.findOne("follow_defense_controls", bson.M{"_id": "@executor"}, &ctrlExec); err != nil {
		return err
	}
	if !defenseNear(ctrlX.RatePerSecond, 2.5, 1e-6) || ctrlX.NextAllowedAt.Before(time.Now().UTC().Add(55*time.Second)) {
		return fmt.Errorf("endpoint 429 must halve and pause %s, got %+v", chLimitX, ctrlX)
	}
	if !defenseNear(ctrlExec.RatePerSecond, 5.0, 1e-6) || ctrlExec.NextAllowedAt.After(time.Now().UTC().Add(5*time.Second)) {
		return fmt.Errorf("endpoint 429 must not halve/pause @executor, got %+v", ctrlExec)
	}
	if err := d.count("follow_defense_actions", bson.M{"_id": limXID, "status": "pending", "failures": 0}, 1); err != nil {
		return fmt.Errorf("429 must not burn failure budget: %w", err)
	}

	// Wait past @executor's normal ~200ms interval; chLimitY must execute while chLimitX stays paused 60s.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(260 * time.Millisecond):
	}
	if err := s.Injected(ctx, vars, handler); err != nil {
		return fmt.Errorf("injected 429 global pass: %w", err)
	}
	if err := d.findOne("follow_defense_controls", bson.M{"_id": "@executor"}, &ctrlExec); err != nil {
		return err
	}
	if !defenseNear(ctrlExec.RatePerSecond, 2.5, 1e-6) || ctrlExec.NextAllowedAt.Before(time.Now().UTC().Add(55*time.Second)) {
		return fmt.Errorf("global 429 must halve and pause @executor ~60s, got %+v", ctrlExec)
	}
	if err := d.count("follow_defense_actions", bson.M{"_id": limYID, "status": "pending", "failures": 0}, 1); err != nil {
		return err
	}

	// Pass 4c: while @executor is globally paused, zero HTTP calls are allowed.
	if err := s.Injected(ctx, vars, nil); err != nil {
		return fmt.Errorf("globally paused executor must not dial HTTP: %w", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(httpErrs) > 0 {
		return errors.Join(httpErrs...)
	}
	if banCalls["u-ok"] != 1 || banCalls["u-dup"] != 1 || banCalls["u-bad400"] != 1 || banCalls["u-retry503"] != 2 ||
		banCalls["u-limx"] != 1 || banCalls["u-limy"] != 1 || annCalls != 1 {
		return fmt.Errorf("unexpected provider call counts: bans=%v anns=%d", banCalls, annCalls)
	}
	return nil
}
