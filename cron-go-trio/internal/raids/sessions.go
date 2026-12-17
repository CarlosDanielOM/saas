package raids

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	quiet      = 5 * time.Minute
	retention  = 72 * time.Hour
	purgeAfter = retention + time.Hour
	batch      = 200
)

type Sessions struct {
	env                                                                       *core.Env
	sessions, followers, requests, settings, events, users, controls, actions *mongo.Collection
}

func NewSessions(db *mongo.Database, env *core.Env) *Sessions {
	return &Sessions{env: env, sessions: journal(db, "raid_sessions"), followers: journal(db, "raid_followers"),
		requests: journal(db, "raid_moderation_requests"), settings: db.Collection("follow_defense_settings"),
		events: db.Collection("domain_events"), users: db.Collection("users"),
		controls: journal(db, "follow_defense_controls"), actions: journal(db, "follow_defense_actions")}
}

func sessionsFor(ctx context.Context, env *core.Env) (*Sessions, error) {
	db, err := env.Mongo.Database(ctx, "raid-sessions")
	if err != nil {
		return nil, err
	}
	return NewSessions(db, env), nil
}

func (s *Sessions) now() time.Time { return s.env.Clock.Now().UTC().Truncate(time.Millisecond) }

func FindRaidSession(ctx context.Context, env *core.Env, channel string, at int64) (M, error) {
	s, err := sessionsFor(ctx, env)
	if err != nil {
		return nil, err
	}
	return s.find(ctx, channel, time.UnixMilli(at))
}

func captures(row M, at time.Time) bool {
	return row != nil && !at.After(date(row["captureUntil"])) && (row["endedAt"] == nil || at.Before(date(row["endedAt"])))
}

func (s *Sessions) find(ctx context.Context, channel string, at time.Time) (M, error) {
	row, err := one(s.sessions.FindOne(ctx, M{"channelID": channel, "startedAt": dueAt(at), "purgeAt": activeAt(s.now())},
		options.FindOne().SetSort(bson.D{{Key: "startedAt", Value: -1}, {Key: "_id", Value: -1}})))
	if err != nil || !captures(row, at) {
		return nil, err
	}
	return row, nil
}

func (s *Sessions) next(ctx context.Context, channel string, at time.Time) (M, error) {
	return one(s.sessions.FindOne(ctx, M{"channelID": channel, "startedAt": activeAt(at)}, options.FindOne().SetSort(M{"startedAt": 1})))
}

func reassign(id string, start time.Time) M {
	return M{"sessionID": id, "queuedRequestIDs": A{}, "eligibleRequestIDs": A{}, "purgeAt": start.Add(purgeAfter)}
}

func (s *Sessions) extendCapture(ctx context.Context, row M, at time.Time) error {
	_, err := s.sessions.UpdateOne(ctx, M{"_id": row["_id"]}, M{"$max": M{"captureUntil": earliest(date(row["expiresAt"]), at.Add(quiet))}})
	return err
}

func (s *Sessions) record(ctx context.Context, marker M) (M, error) {
	channel, event := str(marker["channelID"]), str(marker["eventID"])
	id := identity(channel, event)
	at := time.UnixMilli(ms(marker["createdAt"]))
	expires := at.Add(retention)
	if !expires.After(s.now()) {
		return nil, nil
	}
	next, err := s.next(ctx, channel, at)
	if err != nil {
		return nil, err
	}
	err = insert(ctx, s.sessions, id, M{
		"channelID": channel, "eventID": event, "raiderID": marker["raiderChannelID"],
		"raiderLogin": str(marker["raiderChannelLogin"]), "raiderName": str(marker["raiderChannelName"]), "viewers": doc.NumberValue(doc.Number(marker["raidViewers"])),
		"startedAt": at, "endedAt": next["startedAt"], "captureUntil": at.Add(quiet), "retentionHours": 72, "expiresAt": expires,
		"backfillUntil": s.now(), "purgeAt": at.Add(purgeAfter), "backfillCursor": "", "backfillDone": false, "manualRequestID": "",
	})
	if err != nil {
		return nil, err
	}
	// A concurrent raid may have been inserted while the upsert was in flight.
	next, err = s.next(ctx, channel, at)
	if err != nil {
		return nil, err
	}
	window := M{"$gte": at}
	if next != nil {
		window["$lt"] = next["startedAt"]
		if err = set(ctx, s.sessions, M{"_id": id}, M{"endedAt": next["startedAt"]}); err != nil {
			return nil, err
		}
	}
	stored, err := one(s.sessions.FindOne(ctx, M{"_id": id}))
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return nil, errors.New("missing inserted raid session")
	}
	_, err = s.sessions.UpdateMany(ctx, M{"channelID": channel, "startedAt": M{"$lt": at}, "$or": A{M{"endedAt": nil}, M{"endedAt": activeAt(at)}}}, M{"$set": M{"endedAt": at}})
	if err != nil {
		return nil, err
	}
	_, err = s.followers.UpdateMany(ctx, M{"channelID": channel, "followedAt": window, "sessionID": M{"$ne": id}}, M{"$set": reassign(id, date(stored["startedAt"]))})
	if err != nil {
		return nil, err
	}
	last, err := one(s.followers.FindOne(ctx, M{"sessionID": id}, options.FindOne().SetSort(M{"followedAt": -1})))
	if err != nil {
		return nil, err
	}
	if last != nil {
		if err = s.extendCapture(ctx, stored, date(last["followedAt"])); err != nil {
			return nil, err
		}
	}
	return one(s.sessions.FindOne(ctx, M{"_id": id}))
}

func RecordRaidFollow(ctx context.Context, env *core.Env, follow M) (M, error) {
	s, err := sessionsFor(ctx, env)
	if err != nil {
		return nil, err
	}
	return s.recordFollow(ctx, follow)
}

func (s *Sessions) recordFollow(ctx context.Context, follow M) (M, error) {
	at := date(follow["followedAt"])
	if at.IsZero() || at.After(s.now()) {
		return nil, nil
	}
	channel, event := str(follow["channelID"]), str(follow["eventID"])
	session, err := s.find(ctx, channel, at)
	if err != nil || session == nil || !date(session["expiresAt"]).After(s.now()) {
		return nil, err
	}
	id := identity(channel, event)
	fields := reassign(str(session["_id"]), date(session["startedAt"]))
	fields["channelID"], fields["eventID"], fields["userID"] = channel, event, follow["followerID"]
	fields["login"], fields["name"] = str(follow["followerLogin"]), str(follow["followerName"])
	fields["followedAt"], fields["recordedAt"] = at, s.now()
	if err = insert(ctx, s.followers, id, fields); err != nil {
		return nil, err
	}
	if err = s.extendCapture(ctx, session, at); err != nil {
		return nil, err
	}
	latest, err := s.find(ctx, channel, at)
	if err != nil {
		return nil, err
	}
	if latest != nil && latest["_id"] != session["_id"] {
		if err = set(ctx, s.followers, M{"_id": id}, reassign(str(latest["_id"]), date(latest["startedAt"]))); err != nil {
			return nil, err
		}
	}
	if latest != nil {
		session = latest
	}
	state, err := GetFollowDefenseStatus(ctx, s.env, channel)
	if err != nil {
		return nil, err
	}
	request := str(state["raidRequestID"])
	if request != "" && state["raidSessionID"] == session["_id"] && activated(state, request, s.now()) {
		_, err = s.followers.UpdateOne(ctx, M{"_id": id, "sessionID": session["_id"]}, M{"$addToSet": M{"eligibleRequestIDs": request}})
		if err != nil {
			return nil, err
		}
		err = set(ctx, s.requests, M{"_id": request, "status": "completed", "expiresAt": activeAt(s.now())}, M{"status": "active"})
	}
	return session, err
}
