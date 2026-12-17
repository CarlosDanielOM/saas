package main

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const scheduledTimerPrefix = "timer:channel:" + scheduledChannel + ":"
const scheduledGrowthKey = "test-timer-pseudonym-00000000000000000000"

func scheduledHeartbeat(ctx context.Context, s *lab.Suite, id, expected string) error {
	for prefix, want := range map[string]string{"heartbeat:": expected, "heartbeat-unit:": "minutes"} {
		key := scheduledTimerPrefix + prefix + id
		if got, err := s.Redis.Get(ctx, key).Result(); err != nil || got != want {
			return fmt.Errorf("incorrect %s, expected %s", key, want)
		}
		if ttl, err := s.Redis.PTTL(ctx, key).Result(); err != nil || ttl != -1 {
			return fmt.Errorf("unexpected expiry on %s", key)
		}
	}
	return nil
}

func scheduledTimers(ctx context.Context, s *lab.Suite) error {
	if err := scheduledCommandRecovery(ctx, s); err != nil {
		return err
	}
	if err := scheduledRewardRecovery(ctx, s); err != nil {
		return err
	}
	owner := bson.NewObjectID()
	account := bson.M{"id": scheduledChannel, "type": "twitch", "name": "timerhost", "actived": true, "has_permissions": true, "chat_enabled": true}
	if _, err := s.DB.Collection("users").InsertOne(ctx, bson.M{"_id": owner, "accounts": bson.A{account}, "plan_tier": "premium"}); err != nil {
		return err
	}
	for _, cmd := range []struct {
		name, message string
		cooldown      int
	}{
		{"echo", "Café &t #(echo)", 90}, {"bye", "再见", 0}, {"off", "never", 0},
	} {
		_, err := s.DB.Collection("commands").InsertOne(ctx, bson.M{"channelID": scheduledChannel, "cmd": cmd.name, "name": cmd.name,
			"activation": "command", "enabled": cmd.name != "off", "userLevel": 10, "cooldown": cmd.cooldown, "message": cmd.message})
		if err != nil {
			return err
		}
	}
	p := s.Redis.Pipeline()
	p.SAdd(ctx, "timer:active", scheduledChannel, "999999")
	p.HSet(ctx, "timer:channel:999999:timers", "unowned", `{"_id":"unowned","active":true,"frequency":1,"frequencyUnit":"minutes","message":"never"}`)
	p.HSet(ctx, scheduledTimerPrefix+"timers", map[string]string{
		"due":      `{"_id":"due","name":"hydrate","active":true,"frequency":3,"frequencyUnit":"minutes","message":"  Hola $(user) 🌊 #(echo 茶) #(off) #(echo again) #(bye)  "}`,
		"legacy":   `{"_id":42,"name":"later","active":true,"frequency":2,"message":"later"}`,
		"disabled": `{"_id":"disabled","active":false,"frequencyUnit":"minutes","frequency":1,"message":"never"}`,
		"broken":   "{",
	})
	p.Set(ctx, scheduledTimerPrefix+"heartbeat:42", "1", 0)
	p.Set(ctx, scheduledTimerPrefix+"heartbeat:due", "2", 0)
	if _, err := p.Exec(ctx); err != nil {
		return err
	}
	vars := scheduledTwitchVars()
	vars["GROWTH_HMAC_KEY"] = scheduledGrowthKey
	start := time.Now().UTC().Truncate(time.Millisecond)
	for pass, calls := range []int{1, 3, 0} {
		index := 0
		err := scheduledPass(ctx, s, vars, calls, func(w http.ResponseWriter, r *http.Request) error {
			msg, err := scheduledChat(r)
			if err != nil {
				return err
			}
			if msg != []string{"Hola timerhost 🌊", "Café 茶", "再见"}[index] {
				return fmt.Errorf("unexpected timer or reference text at %d", index)
			}
			if pass == 0 {
				fmt.Fprint(w, `{"data":[{"message_id":"held","is_sent":false,"drop_reason":{"message":"review"}}]}`)
			} else {
				fmt.Fprintf(w, `{"data":[{"message_id":"sent-%d","is_sent":true}]}`, index)
			}
			index++
			return nil
		})
		if err != nil {
			return err
		}
		if err := scheduledHeartbeat(ctx, s, "42", fmt.Sprint(6+pass)); err != nil {
			return err
		}
		if err := scheduledHeartbeat(ctx, s, "due", []string{"0", "0", "1"}[pass]); err != nil {
			return err
		}
		if err := scheduledAbsent(ctx, s, scheduledTimerPrefix+"heartbeat:disabled", scheduledTimerPrefix+"heartbeat-unit:disabled", scheduledTimerPrefix+"heartbeat:broken", "timer:channel:999999:heartbeat:unowned"); err != nil {
			return err
		}
		if pass == 0 {
			if err := scheduledCount(ctx, s, "growth_outbox", bson.M{}, 0); err != nil {
				return err
			}
			if err := scheduledCount(ctx, s, "activity_logs", bson.M{}, 2); err != nil {
				return err
			}
			if err := scheduledAbsent(ctx, s, "command:execution:cooldown:"+scheduledChannel+":echo", scheduledChannel+":commands:echo"); err != nil {
				return err
			}
			// Advance the same timer to its next due tick. A held outer send must have skipped all references.
			if err := s.Redis.Set(ctx, scheduledTimerPrefix+"heartbeat:due", "2", 0).Err(); err != nil {
				return err
			}
		} else {
			if err := scheduledCount(ctx, s, "growth_outbox", bson.M{}, 1); err != nil {
				return err
			}
			if err := scheduledCount(ctx, s, "activity_logs", bson.M{}, 10); err != nil {
				return err
			}
		}
	}
	cooldown := "command:execution:cooldown:" + scheduledChannel + ":echo"
	if value, err := s.Redis.Get(ctx, cooldown).Result(); err != nil || value != "1" {
		return fmt.Errorf("missing reference cooldown claim")
	}
	if err := scheduledTTL(ctx, s, cooldown, 90*time.Second); err != nil {
		return err
	}
	if err := scheduledTTL(ctx, s, scheduledChannel+":commands:echo", time.Hour); err != nil {
		return err
	}
	if err := scheduledTimerActivity(ctx, s, start); err != nil {
		return err
	}
	return scheduledTimerGrowth(ctx, s, owner, start)
}
