package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const scheduledPending = "twitch:temporary-roles:pending-announcements:" + scheduledChannel
const scheduledMods = "twitch:" + scheduledChannel + ":moderators"

func scheduledRoleCache(ctx context.Context, s *lab.Suite, seed bool) error {
	ids := []string{"22"}
	names := []string{"kept"}
	display := []string{"Kept"}
	mapping := map[string]string{"kept": "22"}
	if seed {
		ids = append(ids, "21")
		names = append(names, "removed")
		display = append(display, "Removed")
		mapping["removed"] = "21"
	}
	data := []map[string]string{}
	for i, id := range ids {
		data = append(data, map[string]string{"user_id": id, "user_login": names[i]})
	}
	encoded, err := json.Marshal(map[string]any{"data": data, "ids": ids, "logins": names, "displayNames": display})
	if err != nil {
		return err
	}
	if seed {
		p := s.Redis.Pipeline()
		p.Set(ctx, scheduledMods, encoded, time.Minute)
		p.SAdd(ctx, scheduledMods+":ids", ids)
		p.SAdd(ctx, scheduledMods+":logins", names)
		p.HSet(ctx, scheduledMods+":mapping", mapping)
		_, err := p.Exec(ctx)
		return err
	}
	raw, err := s.Redis.Get(ctx, scheduledMods).Bytes()
	var got, want map[string]any
	if err != nil || json.Unmarshal(raw, &got) != nil || json.Unmarshal(encoded, &want) != nil || !reflect.DeepEqual(got, want) {
		return fmt.Errorf("moderator JSON cache not pruned")
	}
	for suffix, expected := range map[string][]string{":ids": ids, ":logins": names} {
		members, err := s.Redis.SMembers(ctx, scheduledMods+suffix).Result()
		if err != nil || !slices.Equal(members, expected) {
			return fmt.Errorf("stale moderator %s", suffix)
		}
	}
	if cached, err := s.Redis.HGetAll(ctx, scheduledMods+":mapping").Result(); err != nil || !reflect.DeepEqual(cached, mapping) {
		return fmt.Errorf("stale moderator mapping")
	}
	return scheduledTTL(ctx, s, scheduledMods, 2*time.Hour)
}

func scheduledRoles(ctx context.Context, s *lab.Suite) error {
	if err := s.Once(ctx, scheduledTwitchVars()); err != nil {
		return err
	}
	if err := scheduledAbsent(ctx, s, "worker:temporary-roles:lock"); err != nil {
		return err
	}
	start := time.Now().UTC().Truncate(time.Millisecond)
	past, future := start.Add(-time.Hour), start.Add(time.Hour)
	const mods = "temporary_moderators"
	const board = "site:analytics:live:channels"
	for _, item := range []struct {
		collection, id, name string
		expires              time.Time
	}{
		{"vips", "11", "  @@ÁGATA🌵 ", past}, {"vips", "12", "Retry", past}, {"vips", "13", "Future", future},
		{"vips", "14", "Disabled", past}, {"vips", "15", "Missing", past}, {mods, "21", "Removed", past}, {mods, "22", "Kept", future},
	} {
		doc := bson.M{"_id": bson.NewObjectID(), "channelID": scheduledChannel, "userID": item.id, "username": item.name, "expireTimestamp": item.expires}
		if item.collection == "vips" {
			doc["vip"] = item.id != "14"
		}
		if item.id == "11" || item.id == "15" {
			delete(doc, "expireTimestamp")
		}
		if item.id == "11" {
			doc["expireDate"] = bson.M{"year": 2000, "month": 0, "day": 3}
		}
		if _, err := s.DB.Collection(item.collection).InsertOne(ctx, doc); err != nil {
			return err
		}
	}
	if err := scheduledRoleCache(ctx, s, true); err != nil {
		return err
	}
	if err := scheduledAccount(ctx, s, false); err != nil {
		return err
	}
	// Missing permissions are retriable. Neither role can be removed with an app token.
	vars := scheduledTwitchVars()
	if err := scheduledPass(ctx, s, vars, 0, nil); err != nil {
		return err
	}
	if err := scheduledAbsent(ctx, s, scheduledPending); err != nil {
		return err
	}
	if err := scheduledCount(ctx, s, "vips", bson.M{}, 5); err != nil {
		return err
	}
	if err := scheduledCount(ctx, s, mods, bson.M{}, 2); err != nil {
		return err
	}
	if err := scheduledAccount(ctx, s, true); err != nil {
		return err
	}
	for pass, stamp := range []time.Time{start.Add(-24 * time.Hour), start} {
		live, err := json.Marshal([]bson.M{{"channelID": scheduledChannel, "fetchedAt": stamp}})
		if err != nil {
			return err
		}
		if err := s.Redis.Set(ctx, board, live, time.Hour).Err(); err != nil {
			return err
		}
		seen := map[string]bool{}
		chats := []string{}
		err = scheduledPass(ctx, s, vars, 3+pass, func(w http.ResponseWriter, r *http.Request) error {
			if r.Method == "POST" {
				message, err := scheduledChat(r)
				if err != nil {
					return err
				}
				chats = append(chats, message)
				fmt.Fprintf(w, `{"data":[{"message_id":"notice-%d","is_sent":true}]}`, len(chats))
				return nil
			}
			q := r.URL.Query()
			id := q.Get("user_id")
			path := map[string]string{"11": "/helix/channels/vips", "12": "/helix/channels/vips", "21": "/helix/moderation/moderators"}[id]
			if r.Method != "DELETE" || path == "" || r.URL.Path != path || q.Get("broadcaster_id") != scheduledChannel || len(q) != 2 ||
				r.Header.Get("Authorization") != "Bearer fixture-streamer" || seen[id] || (pass == 1 && id != "12") {
				return fmt.Errorf("incorrect or repeated role removal")
			}
			seen[id] = true
			switch {
			case id == "11":
				w.WriteHeader(400)
				fmt.Fprint(w, `{"status":400,"message":"User is NOT a VIP"}`)
			case id == "12" && pass == 0:
				w.WriteHeader(503)
				fmt.Fprint(w, `{"status":503,"message":"temporarily unavailable"}`)
			default:
				w.WriteHeader(204)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if err := scheduledRoleCache(ctx, s, false); err != nil {
			return err
		}
		if err := scheduledCount(ctx, s, mods, bson.M{}, 1); err != nil {
			return err
		}
		if err := scheduledCount(ctx, s, mods, bson.M{"userID": "22", "expireTimestamp": future}, 1); err != nil {
			return err
		}
		keep := bson.A{"13", "14", "15"}
		if pass == 0 {
			keep = append(keep, "12")
		}
		if err := scheduledCount(ctx, s, "vips", bson.M{}, int64(len(keep))); err != nil {
			return err
		}
		if err := scheduledCount(ctx, s, "vips", bson.M{"userID": bson.M{"$in": keep}, "_id": bson.M{"$type": "objectId"}}, int64(len(keep))); err != nil {
			return err
		}
		if pass == 0 {
			if len(chats) != 0 {
				return fmt.Errorf("stale live board flushed announcements")
			}
			entries, err := s.Redis.LRange(ctx, scheduledPending, 0, -1).Result()
			if err != nil || len(entries) != 2 {
				return fmt.Errorf("missing offline announcements")
			}
			for i, entry := range entries {
				var v map[string]string
				if json.Unmarshal([]byte(entry), &v) != nil || len(v) != 4 || v["userID"] != []string{"11", "21"}[i] || v["role"] != []string{"vip", "moderator"}[i] || v["username"] != []string{"ágata🌵", "removed"}[i] {
					return fmt.Errorf("wrong offline announcement %d", i)
				}
				at, err := time.Parse(time.RFC3339Nano, v["removedAt"])
				if err != nil || at.Before(start) || at.After(time.Now()) {
					return fmt.Errorf("invalid removal time")
				}
			}
			if err := scheduledTTL(ctx, s, scheduledPending, 14*24*time.Hour); err != nil {
				return err
			}
		} else if !slices.Equal(chats, []string{"@ágata🌵 has been removed from VIP", "@retry has been removed from VIP", "@removed has been removed from moderator"}) {
			return fmt.Errorf("wrong live announcement order, normalization or count")
		}
	}
	if err := scheduledPass(ctx, s, vars, 0, nil); err != nil {
		return err
	}
	if err := scheduledAbsent(ctx, s, scheduledPending); err != nil {
		return err
	}
	if err := scheduledIndex(ctx, s, mods, "expireTimestamp", false, false); err != nil {
		return err
	}
	// This channel existed only in the cache. Activity must be suppressed for a deleted account.
	return scheduledCount(ctx, s, "activity_logs", bson.M{}, 0)
}
