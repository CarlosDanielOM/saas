package defense

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/raids"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const retentionSeconds = 48 * 60 * 60

// These transactions are shared with the TypeScript producers. Redis TIME
// decides expiry and the lock token protects acknowledgements from late sends.
//
//go:embed suppress.lua
var suppressScript string

//go:embed claim.lua
var claimScript string

//go:embed ack.lua
var ackScript string

func ShouldSuppressFollowAlerts(ctx context.Context, env *core.Env, channel string, eventID ...string) (bool, error) {
	if len(eventID) > 0 && eventID[0] != "" {
		return SuppressFollowAnnouncement(ctx, env, channel, eventID[0])
	}
	c, err := env.Redis.Client(ctx, "shouldSuppressFollowAlerts")
	if err != nil {
		return false, nil
	}
	prefs, err := cached(ctx, c, key(channel, "settings"))
	if err != nil || prefs["enabled"] == false {
		return false, nil
	}
	state, err := raids.GetFollowDefenseStatus(ctx, env, channel)
	expires := integer(state["expiresAt"])
	if err != nil || expires > 0 && expires <= env.Clock.Now().UnixMilli() {
		return false, nil
	}
	mode := str(state["mode"])
	return mode == "silent" || mode == "protection" || mode == "attack", nil
}

func SuppressFollowAnnouncement(ctx context.Context, env *core.Env, channel, event string) (bool, error) {
	c, err := env.Redis.Client(ctx, "followDefense.suppressAnnouncement")
	if err != nil {
		return false, err
	}
	hash := sha256.Sum256([]byte(event))
	receipt := key(channel, "suppressed:"+hex.EncodeToString(hash[:]))
	result, err := c.Eval(ctx, suppressScript, []string{key(channel, "state"), key(channel, "settings"), receipt, key(channel, "summary"), summaries}, channel, doc.NewUUID(), retentionSeconds).Slice()
	if err != nil {
		return false, err
	}
	if len(result) != 2 {
		return false, errors.New("Invalid follow suppression result")
	}
	return integer(result[0]) == 1, nil
}

type totals struct{ banned, pending int64 }

func (s *service) outcomes(ctx context.Context, channel string, summary M) (*totals, error) {
	start, end := integer(summary["startedAt"]), integer(summary["lastAt"])
	if start == 0 {
		start = integer(summary["notBefore"]) - 60000
	}
	if end == 0 {
		end = integer(summary["notBefore"])
	}
	statuses, err := s.aggregate(ctx, actions, mongo.Pipeline{
		bson.D{{Key: "$match", Value: M{"channelID": channel, "kind": "ban", "followedAt": M{"$gte": time.UnixMilli(start - 5000), "$lte": time.UnixMilli(end)}}}},
		bson.D{{Key: "$sort", Value: M{"createdAt": -1}}},
		bson.D{{Key: "$group", Value: M{"_id": "$followerID", "status": M{"$first": "$status"}}}},
		bson.D{{Key: "$group", Value: M{"_id": "$status", "count": M{"$sum": 1}}}},
	})
	if err != nil {
		return nil, err
	}
	t := &totals{}
	for _, row := range statuses {
		switch row["_id"] {
		case "succeeded":
			t.banned += integer(row["count"])
		case "pending", "processing":
			t.pending += integer(row["count"])
		}
	}
	return t, nil
}

type preference struct {
	enabled  bool
	language string
}

func (s *service) summaryPreferences(ctx context.Context, channel string) (preference, error) {
	account, accountErr := twitch.New(s.env).Account(ctx, channel)
	chatEnabled := accountErr == nil && account != nil && account.ChatEnabled
	// Cached accounts predating the flag default to enabled. The public
	// account struct flattens a missing chat_enabled and "false" to false.
	if accountErr == nil && account != nil && !chatEnabled {
		flag, err := s.cache.HGet(ctx, "accounts:twitch:"+channel+":data", "chat_enabled").Result()
		if err != nil && err != redis.Nil {
			return preference{}, err
		}
		chatEnabled = flag != "false"
	}
	config, err := one(s.coll("eventsubs").FindOne(ctx, M{"channelID": channel, "type": "channel.follow"}))
	if err != nil {
		return preference{}, err
	}
	prefs, err := one(s.coll(settings).FindOne(ctx, M{"channelID": channel}))
	if err != nil {
		return preference{}, err
	}
	enabled := chatEnabled && prefs["enabled"] != false && config["enabled"] != false &&
		(config == nil || doc.Trimmed(config, "message") != "" || doc.Truthy(config["todayFollows"]))
	return preference{enabled, str(prefs["language"])}, nil
}

// Spanish groups only five or more digits. Counts are always nonnegative.
func grouped(n int64, language string) string {
	text := decimal(n)
	sep := ","
	if language == "es" {
		if len(text) < 5 {
			return text
		}
		sep = "."
	}
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + sep + text[i:]
	}
	return text
}

func summaryMessage(count int64, language string, attack *totals) string {
	n := grouped(count, language)
	if attack != nil {
		banned, pending := grouped(attack.banned, language), grouped(attack.pending, language)
		queued := ""
		if language == "es" {
			if attack.pending != 0 {
				queued = pending + " bans en cola."
			}
			return fmt.Sprintf("Ataque: %s anuncios de follow bloqueados; %s cuentas baneadas hasta ahora. %s", n, banned, queued)
		}
		if attack.pending != 0 {
			queued = pending + " bans queued."
		}
		return fmt.Sprintf("Attack: %s follow announcements blocked; %s accounts banned so far. %s", n, banned, queued)
	}
	if language == "es" {
		if count == 1 {
			return "Recibimos 1 follow adicional mientras los anuncios estaban en pausa. ¡Gracias por seguir el canal!"
		}
		return "Recibimos " + n + " follows adicionales mientras los anuncios estaban en pausa. ¡Gracias por seguir el canal!"
	}
	words := "follows were"
	if count == 1 {
		words = "follow was"
	}
	return n + " additional " + words + " received while announcements were paused. Thanks for following!"
}

var errSummarySendFailed = errors.New("follow defense summary send failed")

func msTime(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

type summaryDelivery struct {
	env         *core.Env
	preferences func(context.Context, string) (preference, error)
	claim       func(context.Context, string, string) (M, error)
	outcomes    func(context.Context, string, M) (*totals, error)
	send        func(context.Context, string, string) bool
	ack         func(context.Context, string, string, M, bool) error
	now         func() int64
}

func (d summaryDelivery) deliver(ctx context.Context, channel string) (sent bool, err error) {
	_, sent, _, err = d.deliverClaimed(ctx, channel)
	return sent, err
}

func (d summaryDelivery) deliverClaimed(ctx context.Context, channel string) (claimed, sent, failed bool, err error) {
	token := doc.NewUUID()
	prefs, err := d.preferences(ctx, channel)
	if err != nil {
		return false, false, false, err
	}
	summary, err := d.claim(ctx, channel, token)
	if err != nil || summary == nil {
		return false, false, false, err
	}
	claimed = true
	endItem := core.BeginWorkerItem(d.env, msTime(integer(summary["notBefore"])))
	var itemErr error
	defer func() {
		if itemErr == nil {
			itemErr = err
		}
		if failed {
			core.WorkerRetry(d.env)
		}
		endItem(itemErr)
	}()
	completed := !prefs.enabled || d.now() > integer(summary["notBefore"])+300000
	defer func() { err = errors.Join(err, d.ack(ctx, channel, token, summary, completed)) }()
	if completed {
		return true, false, false, nil
	}
	var attack *totals
	if summary["attack"] == true {
		attack, err = d.outcomes(ctx, channel, summary)
		if err != nil {
			return true, false, false, err
		}
	}
	completed = d.send(ctx, channel, summaryMessage(integer(summary["count"]), prefs.language, attack))
	if !completed {
		failed = true
		itemErr = errSummarySendFailed
	}
	return true, completed, failed, nil
}

func (s *service) claimSummary(ctx context.Context, channel, token string) (M, error) {
	result, err := s.cache.Eval(ctx, claimScript, []string{key(channel, "summary"), key(channel, "state"), summaries, key(channel, "summary-lock")}, channel, token, retentionSeconds).Slice()
	if err != nil {
		return nil, err
	}
	if len(result) != 2 {
		return nil, errors.New("Invalid follow summary result")
	}
	if integer(result[0]) == 0 {
		return nil, nil
	}
	summary := parse(result[1])
	if summary == nil {
		return nil, errors.New("Invalid claimed summary")
	}
	return summary, nil
}

func (s *service) ackSummary(ctx context.Context, channel, token string, summary M, completed bool) error {
	done := "0"
	if completed {
		done = "1"
	}
	return s.cache.Eval(ctx, ackScript, []string{key(channel, "summary"), summaries, key(channel, "summary-lock")}, channel, token, summary["id"], integer(summary["count"]), done, retentionSeconds).Err()
}

func (s *service) sendSummaries(ctx context.Context) error {
	_, _, err := s.sendSummariesCount(ctx)
	return err
}

func (s *service) sendSummariesCount(ctx context.Context) (int, int, error) {
	channels, err := s.cache.ZRangeByScore(ctx, summaries, &redis.ZRangeBy{Min: "0", Max: decimal(s.ms()), Count: 25}).Result()
	if err != nil {
		return 0, 0, err
	}
	d := summaryDelivery{env: s.env, preferences: s.summaryPreferences, claim: s.claimSummary, outcomes: s.outcomes, ack: s.ackSummary, now: s.ms,
		send: func(ctx context.Context, ch, msg string) bool { return !s.chat(ctx, ch, msg).failed }}
	claimedCount, failedCount := 0, 0
	for _, channel := range channels {
		if stop := s.stopping(ctx); stop != nil {
			return claimedCount, failedCount, stop
		}
		claimed, _, failed, err := d.deliverClaimed(ctx, channel)
		if claimed {
			claimedCount++
		}
		if failed {
			failedCount++
		}
		if err != nil {
			return claimedCount, failedCount, err
		}
	}
	return claimedCount, failedCount, nil
}
