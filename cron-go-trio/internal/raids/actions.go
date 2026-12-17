package raids

import (
	"context"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func CancelledThrough(ctx context.Context, env *core.Env, channel string) (int64, error) {
	s, err := sessionsFor(ctx, env)
	if err != nil {
		return 0, err
	}
	return s.cancelledThrough(ctx, channel)
}

func (s *Sessions) cancelledThrough(ctx context.Context, channel string) (int64, error) {
	row, err := one(s.controls.FindOne(ctx, M{"_id": channel}))
	if row["cancelledThrough"] == nil {
		return 0, err
	}
	return date(row["cancelledThrough"]).UnixMilli(), err
}

// ActionCancelled runs immediately before execution. A late raid may have
// reassigned the follower after the action was durably queued.
func ActionCancelled(ctx context.Context, env *core.Env, action M) (bool, error) {
	if action["kind"] != "ban" {
		return false, nil
	}
	channel := str(action["channelID"])
	if str(action["raidSessionID"]) == "" {
		if action["authorization"] == "manual" || action["followedAt"] == nil {
			return false, nil
		}
		session, err := FindRaidSession(ctx, env, channel, date(action["followedAt"]).UnixMilli())
		return session != nil, err
	}
	s, err := sessionsFor(ctx, env)
	if err != nil {
		return false, err
	}
	member, err := exists(ctx, s.followers, M{"channelID": channel, "sessionID": action["raidSessionID"], "userID": action["followerID"]})
	if err != nil || !member {
		return true, err
	}
	authorized, err := exists(ctx, s.requests, M{"_id": action["raidRequestID"], "status": M{"$ne": "cancelled"}, "requestedAt": action["authorizedAt"]})
	return !authorized, err
}

func raidBan(follower, request M, now time.Time) (string, M) {
	channel, user, id := str(follower["channelID"]), str(follower["userID"]), str(request["_id"])
	action := M{"channelID": channel, "eventID": follower["eventID"], "kind": "ban", "mode": "attack", "authorization": "manual", "followerID": user,
		"raidSessionID": follower["sessionID"], "raidFollowerID": follower["_id"], "raidRequestID": id, "reason": "DimaBot confirmed raid session moderation",
		"followedAt": follower["followedAt"], "authorizedAt": request["requestedAt"], "expiresAt": request["expiresAt"],
		"message": "", "status": "pending", "nextAttemptAt": now, "lockedUntil": epoch, "leaseToken": "", "attempts": 0, "failures": 0,
		"lastStatus": 0, "lastMessage": "", "completedAt": nil, "purgeAt": now.Add(7 * day), "auditPending": false, "createdAt": now}
	return identity(channel, id+":"+user, "ban"), action
}

func (s *Sessions) enqueue(ctx context.Context, follower, request M) error {
	now := s.now()
	id, action := raidBan(follower, request, now)
	// Index before insertion so a crash cannot strand an undiscoverable ban.
	err := upsert(ctx, s.controls, str(action["channelID"]), M{"$max": M{"pendingUntil": request["expiresAt"]}, "$setOnInsert": M{
		"cancelledThrough": epoch, "nextAllowedAt": epoch, "lastServedAt": epoch, "ratePerSecond": 5, "successStreak": 0, "lockedUntil": epoch, "leaseToken": ""}})
	if err != nil {
		return err
	}
	filter := M{"_id": id}
	_, err = s.actions.UpdateOne(ctx, filter, M{"$setOnInsert": action, "$set": M{"updatedAt": s.now()}}, options.UpdateOne().SetUpsert(true))
	if mongo.IsDuplicateKeyError(err) {
		ok, lookup := exists(ctx, s.actions, filter)
		if lookup != nil {
			return lookup
		}
		if ok {
			return nil
		}
	}
	return err
}
