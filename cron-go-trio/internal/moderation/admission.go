package moderation

// Admission belongs to producers. The worker consumes admitted rows and
// must never count a message or spend a budget again when processing it.

import (
	"context"
	"regexp"
	"strings"
	"time"

	"dimacron/internal/doc"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func IncludedSpamReviews(tier string) int {
	switch tier {
	case "pro":
		return 3
	case "premium":
		return 2
	}
	return 1
}

func ReviewSource(ordinal int, settings any, tier string) string {
	if !spamEnabled(settings) {
		return ""
	}
	if ordinal >= 1 && ordinal <= IncludedSpamReviews(tier) {
		return "first_message"
	}
	if Paid(tier) && doc.Bool(settings, "spamProtection.reviewAllMessages") {
		return "spam_continuous"
	}
	return ""
}

func spamEnabled(settings any) bool {
	categories := doc.Get(settings, "spamProtection.categories")
	return doc.Get(settings, "spamProtection.enabled") != false && (categories == nil || len(doc.Array(categories)) > 0)
}

var denied = regexp.MustCompile(`(?i)\b(?:don't|dont|do not|never|stop|no|not|prohibido|prohibida|nunca)\b`)
var invitation = regexp.MustCompile(`(?i)\b(?:share|post|drop)\s+(?:your\s+)?(?:channel|twitch|social)(?:\s+links?)?\b|\b(?:comparte|compartan|compartid|publica|publiquen|deja|dejen)\s+(?:(?:tu|tus|su|sus|vuestro|vuestros)\s+)?(?:canal|canales|redes|enlaces)\b`)

func BroadcasterInvited(messages []any) bool {
	for _, message := range messages {
		text := strings.Join(strings.FieldsFunc(doc.String(message, "message"), doc.IsJSSpace), " ")
		if doc.Bool(message, "isBroadcaster") && !denied.MatchString(text) && invitation.MatchString(text) {
			return true
		}
	}
	return false
}

func IsServiceBot(login string) bool {
	switch strings.ToLower(login) {
	case "streamlootsbot", "soundalerts", "streamelements", "nightbot", "tangiabot", "blerp", "streamlabs", "moobot", "fossabot",
		"wizebot", "botrixoficial", "kofistreambot", "pokemoncommunitygame", "sery_bot", "restreambot", "pretzelrocks":
		return true
	}
	return false
}

func (c *Client) ClaimObservedMessage(ctx context.Context, channel, user string) (int, error) {
	raw, _ := doc.Marshal([]string{channel, user})
	id := digest(raw)
	cache, err := c.env.Redis.Client(ctx, "moderation.observedMessage")
	if err != nil {
		return 0, err
	}
	key := "moderation:seen:" + id
	seen, err := cache.Get(ctx, key).Result()
	if err != nil && err != redis.Nil {
		return 0, err
	}
	if seen != "" {
		return 0, nil
	}
	// Legacy markers lack a count. Keep them past the inclusive window.
	const past = 4
	legacy := bson.M{"$and": bson.A{
		bson.M{"$ne": bson.A{bson.M{"$type": "$firstSeenAt"}, "missing"}},
		bson.M{"$eq": bson.A{bson.M{"$type": "$seen"}, "missing"}},
	}}
	increment := bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$seen", 0}}, 1}}
	update := bson.A{bson.M{"$set": bson.M{
		"firstSeenAt": bson.M{"$ifNull": bson.A{"$firstSeenAt", "$$NOW"}},
		"seen":        bson.M{"$cond": bson.A{legacy, past, bson.M{"$min": bson.A{past, increment}}}},
	}}}
	for attempt := 0; ; attempt++ {
		row, err := decode(c.db.Collection("moderation_chatters").FindOneAndUpdate(ctx, bson.M{"_id": id}, update,
			options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)))
		if err != nil {
			if attempt == 0 && mongo.IsDuplicateKeyError(err) {
				continue
			}
			return 0, err
		}
		if n := int(doc.Int(row, "seen")); n > 0 && n < past {
			return n, nil
		}
		return 0, cache.Set(ctx, key, "1", 24*time.Hour).Err()
	}
}

func (c *Client) ClaimSpamReviewBudget(ctx context.Context, channel string) (bool, error) {
	cache, err := c.env.Redis.Client(ctx, "moderation.spamReviewBudget")
	if err != nil {
		return false, err
	}
	n, err := cache.Eval(ctx, spamBudget, []string{"moderation:spam-budget:channel:" + channel, "moderation:spam-budget:global"}, 30, 300).Int64()
	return n == 1, err
}

func (c *Client) ClaimVariationBudget(ctx context.Context, channel string, missing int) (bool, error) {
	if missing < 0 {
		return false, errInvalidGeneration
	}
	cache, err := c.env.Redis.Client(ctx, "moderation.variationGeneration")
	if err != nil {
		return false, err
	}
	n, err := cache.Eval(ctx, variationBudget, []string{"moderation:" + channel + ":variation-words", "moderation:" + channel + ":variation-jobs"}, missing).Int64()
	return n == 1, err
}

const spamBudget = `
        local now = redis.call('TIME')
        local window = math.floor(tonumber(now[1]) / 60)
        local channel = redis.call('HMGET', KEYS[1], 'window', 'count')
        local global = redis.call('HMGET', KEYS[2], 'window', 'count')
        local channelCount = tonumber(channel[1]) == window and tonumber(channel[2]) or 0
        local globalCount = tonumber(global[1]) == window and tonumber(global[2]) or 0
        if channelCount >= tonumber(ARGV[1]) or globalCount >= tonumber(ARGV[2]) then return 0 end
        redis.call('HSET', KEYS[1], 'window', window, 'count', channelCount + 1)
        redis.call('HSET', KEYS[2], 'window', window, 'count', globalCount + 1)
        redis.call('EXPIRE', KEYS[1], 120)
        redis.call('EXPIRE', KEYS[2], 120)
        return 1
    `

const variationBudget = `
        local words = tonumber(redis.call('GET', KEYS[1]) or '0')
        local jobs = tonumber(redis.call('GET', KEYS[2]) or '0')
        if words + tonumber(ARGV[1]) > 500 or jobs >= 30 then return 0 end
        redis.call('INCRBY', KEYS[1], ARGV[1]); redis.call('INCR', KEYS[2])
        if words == 0 then redis.call('EXPIRE', KEYS[1], 86400) end
        if jobs == 0 then redis.call('EXPIRE', KEYS[2], 86400) end
        return 1
    `
