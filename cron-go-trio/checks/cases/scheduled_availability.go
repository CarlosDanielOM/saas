package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func scheduledIndex(ctx context.Context, s *lab.Suite, collection, field string, ttl, sparse bool) error {
	cur, err := s.DB.Collection(collection).Indexes().List(ctx)
	if err != nil {
		return err
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var spec struct {
			Key                bson.M
			Sparse             bool
			ExpireAfterSeconds *int32 `bson:"expireAfterSeconds"`
		}
		if err := cur.Decode(&spec); err != nil {
			return err
		}
		if len(spec.Key) == 1 && spec.Key[field] == int32(1) && spec.Sparse == sparse &&
			((ttl && spec.ExpireAfterSeconds != nil && *spec.ExpireAfterSeconds == 0) || (!ttl && spec.ExpireAfterSeconds == nil)) {
			return nil
		}
	}
	if err := cur.Err(); err != nil {
		return err
	}
	return fmt.Errorf("missing or incorrect %s index on %s", field, collection)
}

func scheduledCommandRecovery(ctx context.Context, s *lab.Suite) error {
	past := time.Now().UTC().Add(-time.Hour)
	future := past.Add(2 * time.Hour)
	for _, cmd := range []string{"restored", "leased", "future"} {
		due, lease := past, past
		if cmd == "leased" {
			lease = future
		}
		if cmd == "future" {
			due = future
		}
		_, err := s.DB.Collection("commands").InsertOne(ctx, bson.M{
			"channelID": scheduledChannel, "cmd": cmd, "enabled": false,
			"availability":      bson.M{"token": "prior", "previousEnabled": true, "pending": false, "restoreAt": due, "nextAt": due},
			"availabilityLease": bson.M{"token": "peer", "until": lease},
		})
		if err != nil {
			return err
		}
		if err := s.Redis.Set(ctx, scheduledChannel+":commands:"+cmd, "cached", time.Hour).Err(); err != nil {
			return err
		}
	}
	if err := s.Once(ctx, scheduledTwitchVars()); err != nil {
		return err
	}
	absent := bson.M{"$exists": false}
	if err := scheduledCount(ctx, s, "commands", bson.M{"cmd": "restored", "enabled": true, "availability": absent, "availabilityLease": absent}, 1); err != nil {
		return err
	}
	for _, cmd := range []string{"leased", "future"} {
		if err := scheduledCount(ctx, s, "commands", bson.M{"cmd": cmd, "enabled": false, "availability.token": "prior", "availabilityLease.token": "peer"}, 1); err != nil {
			return err
		}
		if value, err := s.Redis.Get(ctx, scheduledChannel+":commands:"+cmd).Result(); err != nil || value != "cached" {
			return fmt.Errorf("invalidated suppressed command")
		}
	}
	return scheduledAbsent(ctx, s, scheduledChannel+":commands:restored", "worker:timer:lock")
}

func scheduledRewardRecovery(ctx context.Context, s *lab.Suite) error {
	const collection = "redemptionrewards"
	if err := scheduledAccount(ctx, s, true); err != nil {
		return err
	}
	id := bson.NewObjectID()
	start := time.Now().UTC().Truncate(time.Millisecond)
	past := start.Add(-time.Hour)
	_, err := s.DB.Collection(collection).InsertOne(ctx, bson.M{"_id": id, "channelID": scheduledChannel, "rewardID": "drink", "createdFor": "twitch", "isEnabled": true,
		"availability": bson.M{"token": "old", "previousEnabled": false, "pending": false, "restoreAt": past, "nextAt": past}})
	if err != nil {
		return err
	}
	vars := scheduledTwitchVars()
	var token string
	for pass := range 2 {
		err := scheduledPass(ctx, s, vars, 1, func(w http.ResponseWriter, r *http.Request) error {
			deadline, ok := r.Context().Deadline()
			if !ok || time.Until(deadline) > 15*time.Second || time.Until(deadline) <= 0 {
				return fmt.Errorf("reward PATCH lacks the 15-second deadline")
			}
			q := r.URL.Query()
			var body map[string]any
			if r.Method != "PATCH" || r.URL.Path != "/helix/channel_points/custom_rewards" || q.Get("id") != "drink" || q.Get("broadcaster_id") != scheduledChannel ||
				r.Header.Get("Authorization") != "Bearer fixture-streamer" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["is_enabled"] != false {
				return fmt.Errorf("wrong reward restoration request")
			}
			var row struct{ Availability struct{ Token string } }
			filter := bson.M{"_id": id, "isEnabled": false, "availability.pending": true, "availabilityLease.token": bson.M{"$type": "string", "$ne": ""},
				"availabilityLease.until": bson.M{"$type": "date", "$gte": start.Add(time.Minute), "$lte": time.Now().Add(time.Minute)}}
			if err := s.DB.Collection(collection).FindOne(ctx, filter).Decode(&row); err != nil {
				return fmt.Errorf("missing in-flight reward lease: %w", err)
			}
			if row.Availability.Token == "" || row.Availability.Token == "old" || (pass > 0 && row.Availability.Token != token) {
				return fmt.Errorf("incorrect restoration token")
			}
			token = row.Availability.Token
			// A 200 that confirms the wrong state is still a failure.
			fmt.Fprintf(w, `{"data":[{"is_enabled":%t}]}`, pass == 0)
			return nil
		})
		if err != nil {
			return err
		}
		filter := bson.M{"_id": id, "isEnabled": false, "availabilityLease": bson.M{"$exists": false}}
		if pass == 0 {
			filter["availability.token"] = token
			filter["availability.pending"] = true
			filter["availability.nextAt"] = bson.M{"$type": "date", "$gte": start.Add(30 * time.Second), "$lte": time.Now().Add(30 * time.Second)}
			if err := scheduledCount(ctx, s, collection, filter, 1); err != nil {
				return err
			}
			if err := scheduledPass(ctx, s, vars, 0, nil); err != nil {
				return err
			}
			// Make only this retry due without sleeping for the backoff.
			result, err := s.DB.Collection(collection).UpdateOne(ctx, filter, bson.M{"$set": bson.M{"availability.nextAt": past}})
			if err != nil || result.MatchedCount != 1 {
				return fmt.Errorf("lost pending reward retry")
			}
		} else {
			filter["availability"] = bson.M{"$exists": false}
			if err := scheduledCount(ctx, s, collection, filter, 1); err != nil {
				return err
			}
		}
	}
	for _, name := range []string{"commands", collection} {
		if err := scheduledIndex(ctx, s, name, "availability.nextAt", false, true); err != nil {
			return err
		}
	}
	return nil
}
