package raids

import (
	"context"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func retainedFilter(now time.Time) M {
	return M{"retentionHours": M{"$lt": 72}, "expiresAt": activeAt(now), "startedAt": activeAt(now.Add(-retention))}
}
func backfillFilter(now time.Time) M { return M{"backfillDone": false, "expiresAt": activeAt(now)} }
func recoveryFilter(now time.Time) M {
	return M{"status": "authorizing", "requestedAt": dueAt(now.Add(-10 * time.Second)), "expiresAt": activeAt(now)}
}
func claimFilter(now time.Time) M {
	return M{"status": M{"$in": A{"pending", "active"}}, "nextAttemptAt": dueAt(now), "lockedUntil": dueAt(now), "expiresAt": activeAt(now)}
}

func (s *Sessions) extend(ctx context.Context) (int, error) {
	session, err := one(s.sessions.FindOne(ctx, retainedFilter(s.now())))
	if err != nil || session == nil {
		return 0, err
	}
	start := date(session["startedAt"])
	purge := start.Add(purgeAfter)
	// Widen follower TTLs before advertising the new history window.
	_, err = s.followers.UpdateMany(ctx, M{"sessionID": session["_id"]}, M{"$max": M{"purgeAt": purge}})
	if err != nil {
		return 0, err
	}
	_, err = s.sessions.UpdateOne(ctx, M{"_id": session["_id"]}, M{"$set": M{"retentionHours": 72}, "$max": M{"expiresAt": start.Add(retention), "purgeAt": purge}})
	return 1, err
}

func (s *Sessions) backfill(ctx, stop context.Context) (int, error) {
	session, err := one(s.sessions.FindOne(ctx, backfillFilter(s.now()), options.FindOne().SetSort(M{"startedAt": 1})))
	if err != nil || session == nil {
		return 0, err
	}
	filter := M{"channelID": session["channelID"], "source": "twitch-eventsub", "type": "channel.follow.received",
		"occurredAt": M{"$gte": session["startedAt"], "$lte": session["backfillUntil"]}}
	cursor := str(session["backfillCursor"])
	if cursor != "" {
		id, err := bson.ObjectIDFromHex(cursor)
		if err != nil {
			return 0, err
		}
		filter["_id"] = M{"$gt": id}
	}
	events, err := rows(ctx, s.events, filter, bson.D{{Key: "_id", Value: 1}}, batch)
	if err != nil {
		return 0, err
	}
	for i, event := range events {
		if stop.Err() != nil {
			return i, nil
		}
		raw := doc.Map(event, "payload.event")
		if !doc.Truthy(raw["user_id"]) {
			continue
		}
		_, err = s.recordFollow(ctx, M{"eventID": event["eventKey"], "channelID": session["channelID"], "followerID": textValue(raw["user_id"]),
			"followerLogin": textValue(raw["user_login"]), "followerName": textValue(raw["user_name"]), "followedAt": event["occurredAt"]})
		if err != nil {
			return 0, err
		}
	}
	if len(events) > 0 {
		last, ok := events[len(events)-1]["_id"].(bson.ObjectID)
		if !ok {
			return 0, errProjection
		}
		cursor = last.Hex()
	}
	err = set(ctx, s.sessions, M{"_id": session["_id"], "backfillCursor": session["backfillCursor"]}, M{"backfillCursor": cursor, "backfillDone": len(events) < batch})
	return len(events), err
}

func (s *Sessions) recoverRequest(ctx context.Context, now time.Time) error {
	_, err := s.requests.UpdateMany(ctx, M{"status": M{"$in": A{"authorizing", "pending", "active"}}, "expiresAt": dueAt(now)}, M{"$set": M{"status": "expired"}})
	if err != nil {
		return err
	}
	pending, err := one(s.requests.FindOne(ctx, recoveryFilter(now)))
	if err != nil || pending == nil {
		return err
	}
	state, err := GetFollowDefenseStatus(ctx, s.env, str(pending["channelID"]))
	if err != nil {
		return err
	}
	status := "cancelled"
	if activated(state, str(pending["_id"]), s.now()) {
		status = "pending"
	}
	return set(ctx, s.requests, M{"_id": pending["_id"], "status": "authorizing"}, M{"status": status})
}

func eligibleFilter(request M) M {
	choices := A{M{"recordedAt": dueAt(date(request["requestedAt"]))}}
	if request["includeFuture"] == true {
		choices = append(choices, M{"eligibleRequestIDs": request["_id"]})
	}
	q := M{"sessionID": request["sessionID"], "channelID": request["channelID"], "queuedRequestIDs": M{"$ne": request["_id"]}, "$or": choices}
	if str(request["userID"]) != "" {
		q["userID"] = request["userID"]
	}
	return q
}

func admissionResult(n int, ongoing bool, now time.Time) M {
	status := "completed"
	if n == batch || ongoing {
		status = "active"
	}
	if n != batch {
		now = now.Add(time.Second)
	}
	return M{"status": status, "nextAttemptAt": now}
}

func (s *Sessions) admit(ctx, stop context.Context) (count int, err error) {
	now := s.now()
	if err = s.recoverRequest(ctx, now); err != nil {
		return 0, err
	}
	token := doc.NewUUID()
	request, err := one(s.requests.FindOneAndUpdate(ctx, claimFilter(now), M{"$set": M{"leaseToken": token, "lockedUntil": now.Add(time.Minute)}},
		options.FindOneAndUpdate().SetReturnDocument(options.After).SetSort(bson.D{{Key: "nextAttemptAt", Value: 1}, {Key: "requestedAt", Value: 1}})))
	if err != nil || request == nil {
		return 0, err
	}
	fence := M{"_id": request["_id"], "leaseToken": token}
	defer func() {
		if release := set(ctx, s.requests, fence, M{"lockedUntil": epoch, "leaseToken": ""}); release != nil {
			err = release
		}
	}()
	channel := str(request["channelID"])
	settings, err := one(s.settings.FindOne(ctx, M{"channelID": channel}))
	if err != nil {
		return 0, err
	}
	through, err := s.cancelledThrough(ctx, channel)
	if err != nil {
		return 0, err
	}
	if date(request["requestedAt"]).UnixMilli() <= through || settings["enabled"] == false || settings["attackModeEnabled"] == false {
		return 0, set(ctx, s.requests, fence, M{"status": "cancelled"})
	}
	followers, err := rows(ctx, s.followers, eligibleFilter(request), bson.D{{Key: "followedAt", Value: 1}, {Key: "_id", Value: 1}}, batch)
	if err != nil {
		return 0, err
	}
	for i, follower := range followers {
		if stop.Err() != nil {
			return i, nil
		}
		finish := core.BeginWorkerItem(s.env, time.Time{})
		if err = s.enqueue(ctx, follower, request); err != nil {
			finish(err)
			return 0, err
		}
		_, err = s.followers.UpdateOne(ctx, M{"_id": follower["_id"], "sessionID": request["sessionID"]}, M{"$addToSet": M{"queuedRequestIDs": request["_id"]}})
		finish(err)
		if err != nil {
			return 0, err
		}
	}
	current, err := GetFollowDefenseStatus(ctx, s.env, channel)
	if err != nil {
		return 0, err
	}
	ongoing := request["includeFuture"] == true && activated(current, str(request["_id"]), s.now())
	return len(followers), set(ctx, s.requests, fence, admissionResult(len(followers), ongoing, s.now()))
}

func (s *Sessions) ready(ctx context.Context) (bool, error) {
	now := s.now()
	for _, q := range []struct {
		c      *mongo.Collection
		filter M
	}{
		{s.sessions, retainedFilter(now)}, {s.sessions, backfillFilter(now)}, {s.requests, recoveryFilter(now)}, {s.requests, claimFilter(now)},
	} {
		if ok, err := exists(ctx, q.c, q.filter); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

func (s *Sessions) Tick(ctx, stop context.Context, probe bool) (core.Outcome, error) {
	var out core.Outcome
	retained, err := s.extend(ctx)
	if err != nil || stop.Err() != nil {
		return out, err
	}
	filled, err := s.backfill(ctx, stop)
	if err != nil || stop.Err() != nil {
		return out, err
	}
	admitted, err := s.admit(ctx, stop)
	if err != nil {
		return out, err
	}
	out.Events = retained + filled + admitted
	if probe && stop.Err() == nil {
		out.Ready = filled == batch || admitted == batch
		if !out.Ready {
			out.Ready, err = s.ready(ctx)
		}
	}
	return out, err
}
