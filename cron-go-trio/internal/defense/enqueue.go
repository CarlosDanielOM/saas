package defense

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Use the original compact UTF-8 tuple, including literal HTML and line separators.
func identity(tuple ...any) [32]byte {
	raw, err := doc.Marshal(tuple)
	if err != nil {
		panic(err)
	}
	return sha256.Sum256(raw)
}

func ActionID(channelID, eventID string, kind ...string) string {
	k := "ban"
	if len(kind) > 0 {
		k = kind[0]
	}
	hash := identity(channelID, eventID, k)
	return hex.EncodeToString(hash[:])
}

func (s *service) retain(ctx context.Context, id string, until time.Time) error {
	col := s.coll(controls)
	filter := M{"_id": id}
	update := M{"$max": M{"pendingUntil": until}, "$setOnInsert": M{
		"cancelledThrough": epoch, "nextAllowedAt": epoch, "lastServedAt": epoch,
		"ratePerSecond": 5, "successStreak": 0, "lockedUntil": epoch, "leaseToken": "",
	}}
	_, err := col.UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(true))
	if mongo.IsDuplicateKeyError(err) {
		_, err = col.UpdateOne(ctx, filter, update)
	}
	return err
}

func CancelFollowDefenseActions(ctx context.Context, env *core.Env, channelID string) error {
	s, err := open(ctx, env, "followDefense.cancel")
	if err != nil {
		return err
	}
	now := s.now()
	if err = s.retain(ctx, channelID, epoch); err != nil {
		return err
	}
	if _, err = s.coll(controls).UpdateOne(ctx, M{"_id": channelID}, M{"$max": M{"cancelledThrough": now}}); err != nil {
		return err
	}
	_, err = s.coll(actions).UpdateMany(ctx, M{"channelID": channelID, "status": "pending", "authorizedAt": M{"$lte": now}},
		M{"$set": M{"status": "cancelled", "completedAt": now, "updatedAt": s.now(), "lastMessage": "Cancelled by channel control"}})
	return err
}

func newAction(channel, event, kind, mode string, authorized, now time.Time) M {
	return M{"_id": ActionID(channel, event, kind), "channelID": channel, "eventID": event, "kind": kind,
		"mode": mode, "authorizedAt": authorized, "authorization": "automatic", "followerID": "", "reason": "", "message": "",
		"raidSessionID": "", "raidFollowerID": "", "raidRequestID": "", "status": "pending", "lockedUntil": epoch,
		"nextAttemptAt": now, "leaseToken": "", "attempts": 0, "failures": 0, "lastStatus": 0, "lastMessage": "",
		"completedAt": nil, "auditPending": false, "createdAt": now, "expiresAt": now.Add(time.Hour), "purgeAt": now.Add(7 * 24 * time.Hour)}
}

func insertAction(a M, now time.Time) M {
	return M{"$setOnInsert": a, "$set": M{"updatedAt": now}}
}

func (s *service) enqueue(ctx context.Context, a M) error {
	if err := s.retain(ctx, str(a["channelID"]), a["expiresAt"].(time.Time)); err != nil {
		return err
	}
	filter := M{"_id": a["_id"]}
	col := s.coll(actions)
	_, err := col.UpdateOne(ctx, filter, insertAction(a, s.now()), options.UpdateOne().SetUpsert(true))
	if mongo.IsDuplicateKeyError(err) {
		lookup := col.FindOne(ctx, filter).Err()
		if lookup == nil {
			return nil
		}
		if !errors.Is(lookup, mongo.ErrNoDocuments) {
			return lookup
		}
	}
	return err
}

func banAction(f M, reason string, now time.Time, authorizedAt *int64, wave bool) (M, error) {
	followed := date(f["followedAt"])
	manual := authorizedAt != nil && wave
	if followed.IsZero() || followed.After(now) {
		return nil, nil
	}
	if manual {
		if *authorizedAt > now.UnixMilli() || *authorizedAt <= now.UnixMilli()-maxAge || followed.UnixMilli() > *authorizedAt {
			return nil, nil
		}
	} else if followed.UnixMilli() <= now.UnixMilli()-maxAge {
		return nil, nil
	}
	channel, event, user := str(f["channelID"]), str(f["eventID"]), str(f["followerID"])
	if channel == "" || event == "" || user == "" {
		return nil, errors.New("Invalid defense ban identity")
	}
	authorized := followed
	if authorizedAt != nil {
		authorized = time.UnixMilli(*authorizedAt)
	}
	mode := "protection"
	if strings.Contains(reason, "attack") {
		mode = "attack"
	}
	a := newAction(channel, event, "ban", mode, authorized, now)
	a["followerID"], a["reason"], a["followedAt"] = user, reason, followed
	if manual {
		a["authorization"] = "manual"
	} else if num(f["moderationExpiresAt"]) != 0 {
		a["nextAttemptAt"] = now.Add(2 * time.Second)
	}
	return a, nil
}

func EnqueueFollowDefenseBan(ctx context.Context, env *core.Env, follow bson.M, reason string, authorizedAt ...int64) error {
	var at *int64
	if len(authorizedAt) > 0 {
		at = &authorizedAt[0]
	}
	a, err := banAction(follow, reason, env.Clock.Now().UTC().Truncate(time.Millisecond), at, false)
	if err != nil || a == nil {
		return err
	}
	s, err := open(ctx, env, "followDefense.ban")
	if err != nil {
		return err
	}
	return s.enqueue(ctx, a)
}

func (s *service) enqueueWave(ctx context.Context, channel string, follows []M, authorized *int64) error {
	now := s.now()
	writes := make([]mongo.WriteModel, 0, len(follows))
	for _, f := range follows {
		a, err := banAction(f, attackReason, now, authorized, true)
		if err != nil {
			return err
		}
		if a == nil {
			continue
		}
		if a["channelID"] != channel {
			return errors.New("Invalid defense wave identity")
		}
		writes = append(writes, mongo.NewUpdateOneModel().SetFilter(M{"_id": a["_id"]}).SetUpsert(true).SetUpdate(insertAction(a, now)))
	}
	if len(writes) == 0 {
		return nil
	}
	if err := s.retain(ctx, channel, now.Add(time.Hour)); err != nil {
		return err
	}
	_, err := s.coll(actions).BulkWrite(ctx, writes, options.BulkWrite().SetOrdered(false))
	return err
}
