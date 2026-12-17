package defense

import (
	"context"
	"errors"
	"math"

	"dimacron/internal/doc"
	"dimacron/internal/raids"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func logID(state M) bson.ObjectID {
	ref := []any{"legacy", integer(state["modeStartedAt"])}
	if version := str(state["version"]); version != "" {
		ref = []any{"version", version}
	}
	hash := identity("follow-defense-state", state["channelID"], ref)
	return bson.ObjectID(hash[:12])
}

func trackedEntry(event string, f, result M) (M, error) {
	followed := date(f["followedAt"])
	if followed.IsZero() || str(f["followerID"]) == "" || event == "" {
		return nil, errors.New("Invalid tracked follow")
	}
	entry := M{"eventID": event, "followerID": f["followerID"], "followerLogin": str(f["followerLogin"]),
		"followerName": str(f["followerName"]), "followedAt": followed, "banned": result["banned"] == true}
	if result["status"] != nil {
		entry["banStatus"] = doc.NumberValue(num(result["status"]))
	}
	if result["message"] != nil {
		entry["banMessage"] = result["message"]
	}
	return entry, nil
}

// Preserve tracked order while fetching both the payloads and durable outcomes
// in bounded groups. Old Redis results only apply if no action exists.
func (s *service) snapshot(ctx context.Context, channel string) ([]M, error) {
	ids, err := s.tracked(ctx, channel)
	if err != nil {
		return nil, err
	}
	tracked := make([]M, 0, len(ids))
	for offset := 0; offset < len(ids); offset += 200 {
		group := ids[offset:min(offset+200, len(ids))]
		keys := make([]string, len(group))
		hashes := make([]string, len(group))
		for i, id := range group {
			keys[i] = key(channel, "follow:"+id)
			hashes[i] = ActionID(channel, id)
		}
		values, err := s.cache.MGet(ctx, keys...).Result()
		if err != nil {
			return nil, err
		}
		pending, err := s.find(ctx, actions, M{"_id": M{"$in": hashes}}, options.Find().SetProjection(M{"status": 1, "lastStatus": 1, "lastMessage": 1}))
		if err != nil {
			return nil, err
		}
		byID := map[string]M{}
		for _, a := range pending {
			byID[str(a["_id"])] = a
		}
		for i, id := range group {
			f := parse(values[i])
			if f == nil {
				continue
			}
			var result M
			if a := byID[hashes[i]]; a != nil {
				result = M{"banned": a["status"] == "succeeded", "status": a["lastStatus"], "message": a["lastMessage"]}
			} else {
				result, err = cached(ctx, s.cache, key(channel, "ban:"+id))
				if err != nil {
					return nil, err
				}
			}
			entry, err := trackedEntry(id, f, result)
			if err != nil {
				return nil, err
			}
			tracked = append(tracked, entry)
		}
	}
	return tracked, nil
}

func (s *service) createLog(ctx context.Context, state M, id bson.ObjectID) (M, error) {
	channel := str(state["channelID"])
	tracked, err := s.snapshot(ctx, channel)
	if err != nil || len(tracked) == 0 {
		return nil, err
	}
	marker, err := raids.GetRaidMarker(ctx, s.env, channel)
	if err != nil {
		return nil, err
	}
	now := s.now()
	duration := max(1, math.Round(float64(now.UnixMilli()-integer(state["burstStartedAt"]))/1000))
	mode := str(state["mode"])
	if mode == "normal" {
		mode = "silent"
	}
	log := M{"_id": id, "targetChannelID": channel, "targetChannelLogin": str(state["channelLogin"]),
		"targetChannelName": str(state["channelName"]), "modeTriggered": mode, "triggeredBy": state["triggeredBy"],
		"totalFollows": len(tracked), "velocity": doc.NumberValue(math.Round(float64(len(tracked))/duration*100) / 100),
		"durationSeconds": doc.NumberValue(duration), "isRaid": marker != nil, "trackedFollows": tracked,
		"isHateRaid": state["triggeredBy"] == "manual" && marker != nil, "createdAt": now, "updatedAt": now, "__v": 0}
	if marker != nil {
		if str(marker["raiderChannelID"]) == "" {
			return nil, errors.New("Missing raider identity")
		}
		log["raidInfo"] = M{"raiderChannelID": marker["raiderChannelID"], "raiderChannelLogin": str(marker["raiderChannelLogin"]),
			"raiderChannelName": str(marker["raiderChannelName"]), "raidViewers": doc.NumberValue(num(marker["raidViewers"]))}
	}
	_, err = s.coll(logs).InsertOne(ctx, log)
	if mongo.IsDuplicateKeyError(err) {
		saved, lookup := one(s.coll(logs).FindOne(ctx, M{"_id": id}))
		if lookup != nil {
			return nil, lookup
		}
		if saved != nil {
			return saved, nil
		}
	}
	return log, err
}

func (s *service) persist(ctx context.Context, state M) error {
	id := logID(state)
	log, err := one(s.coll(logs).FindOne(ctx, M{"_id": id}))
	if err != nil {
		return err
	}
	if log == nil {
		log, err = s.createLog(ctx, state, id)
		if err != nil || log == nil {
			return err
		}
	}
	// Always use the winner's frozen classification and follower set, including
	// when the raid marker expired between a failed write and replay.
	ids := []string{}
	for _, f := range doc.Array(log, "trackedFollows") {
		ids = append(ids, doc.String(f, "eventID"))
	}
	_, err = s.coll(actions).UpdateMany(ctx, M{"channelID": state["channelID"], "eventID": M{"$in": ids}, "kind": "ban"},
		M{"$set": M{"auditPending": true, "updatedAt": s.now()}})
	if err != nil {
		return err
	}
	raid := doc.Map(log, "raidInfo")
	if log["isHateRaid"] != true || raid == nil {
		return nil
	}
	return s.applySource(ctx, log, raid)
}

func (s *service) applySource(ctx context.Context, log, raid M) error {
	id := log["_id"]
	filter := M{"targetChannelID": log["targetChannelID"], "raiderChannelID": raid["raiderChannelID"], "appliedLogIDs": M{"$ne": id}}
	now := s.now()
	update := M{
		"$set": M{"targetChannelLogin": log["targetChannelLogin"], "targetChannelName": log["targetChannelName"],
			"raiderChannelLogin": raid["raiderChannelLogin"], "raiderChannelName": raid["raiderChannelName"], "updatedAt": now},
		"$setOnInsert": M{"createdAt": now, "__v": 0},
		"$inc":         M{"count": 1}, "$addToSet": M{"appliedLogIDs": id},
		"$min": M{"firstSeenAt": log["createdAt"]}, "$max": M{"lastSeenAt": log["createdAt"]},
	}
	col := s.coll(sources)
	_, err := col.UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(true))
	if !mongo.IsDuplicateKeyError(err) {
		return err
	}
	res, retry := col.UpdateOne(ctx, filter, update)
	if retry != nil {
		return retry
	}
	if res.MatchedCount > 0 {
		return nil
	}
	filter["appliedLogIDs"] = id
	lookup := col.FindOne(ctx, filter, options.FindOne().SetProjection(M{"_id": 1})).Err()
	if errors.Is(lookup, mongo.ErrNoDocuments) {
		return err
	}
	return lookup
}

func (s *service) reconcile(ctx context.Context) error {
	pending, err := s.find(ctx, actions, M{"auditPending": true}, options.Find().SetLimit(100))
	if err != nil {
		return err
	}
	for _, a := range pending {
		set := M{"trackedFollows.$[follow].banned": a["status"] == "succeeded", "updatedAt": s.now()}
		if status, ok := a["lastStatus"]; ok {
			set["trackedFollows.$[follow].banStatus"] = status
		}
		if message, ok := a["lastMessage"]; ok {
			set["trackedFollows.$[follow].banMessage"] = message
		}
		_, err = s.coll(logs).UpdateMany(ctx, M{"targetChannelID": a["channelID"], "trackedFollows.eventID": a["eventID"]}, M{"$set": set},
			options.UpdateMany().SetArrayFilters([]any{M{"follow.eventID": a["eventID"]}}))
		if err != nil {
			return err
		}
		_, err = s.coll(actions).UpdateOne(ctx, M{"_id": a["_id"], "status": a["status"]}, M{"$set": M{"auditPending": false, "updatedAt": s.now()}})
		if err != nil {
			return err
		}
	}
	return nil
}
