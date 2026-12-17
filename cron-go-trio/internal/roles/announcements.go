package roles

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"dimacron/internal/doc"
	"github.com/redis/go-redis/v9"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

const (
	pendingPrefix        = "twitch:temporary-roles:pending-announcements:"
	pendingSeconds       = 14 * 24 * 60 * 60
	liveKey              = "site:analytics:live:channels"
	compressionThreshold = 5
)

type announcement struct {
	Role      role   `json:"role"`
	Username  string `json:"username"`
	UserID    string `json:"userID"`
	RemovedAt string `json:"removedAt"`
}

type pending interface {
	append(context.Context, string, string) error
	list(context.Context, string) ([]string, error)
	acknowledge(context.Context, string, []string) error
	board(context.Context) (string, error)
}

type redisPending struct{ r *redis.Client }

var appendPending = redis.NewScript(`
redis.call('RPUSH',KEYS[1],ARGV[1])
return redis.call('EXPIRE',KEYS[1],ARGV[2])
`)

func (p redisPending) append(ctx context.Context, id, raw string) error {
	return appendPending.Run(ctx, p.r, []string{pendingPrefix + id}, raw, pendingSeconds).Err()
}

func (p redisPending) list(ctx context.Context, id string) ([]string, error) {
	return p.r.LRange(ctx, pendingPrefix+id, 0, -1).Result()
}

// A concurrent append belongs to a later flush. Trim just the successfully
// sent prefix, and only if the list has not expired or been consumed.
var acknowledgePending = redis.NewScript(`
local count=tonumber(ARGV[1])
if redis.call('LINDEX',KEYS[1],0)~=ARGV[2] or redis.call('LINDEX',KEYS[1],count-1)~=ARGV[3] then return 0 end
redis.call('LTRIM',KEYS[1],count,-1)
return 1
`)

func (p redisPending) acknowledge(ctx context.Context, id string, items []string) error {
	return acknowledgePending.Run(ctx, p.r, []string{pendingPrefix + id}, len(items), items[0], items[len(items)-1]).Err()
}

func (p redisPending) board(ctx context.Context) (string, error) {
	raw, err := p.r.Get(ctx, liveKey).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return raw, err
}

func liveChannels(raw string, now time.Time, maxAge time.Duration) map[string]bool {
	live := map[string]bool{}
	value, err := doc.Parse([]byte(raw))
	if err != nil {
		return live
	}
	for _, item := range doc.Array(value) {
		at, ok := doc.ParseISO(doc.String(item, "fetchedAt"))
		if !ok || at.UnixMilli() <= 0 || now.UnixMilli()-at.UnixMilli() > maxAge.Milliseconds() {
			continue
		}
		if id := textField(item, "channelID"); id != "" {
			live[id] = true
		}
	}
	return live
}

// Some older producers stored numeric IDs. Avoid scientific notation for
// long Twitch IDs when matching the live board or falling back to a user ID.
func textField(row any, key string) string {
	v := doc.Get(row, key)
	if !doc.Truthy(v) {
		return ""
	}
	switch v.(type) {
	case string:
		return doc.String(v)
	case int, int32, int64, float64:
		return doc.FormatNumber(doc.Float(v))
	default:
		return ""
	}
}

func normalizeLogin(value string) string {
	return cases.Lower(language.Und).String(strings.TrimLeft(doc.TrimSpace(value), "@"))
}

func messages(items []string) ([]string, int) {
	users := map[role][]string{}
	seen := map[role]map[string]bool{vip: {}, moderator: {}}
	for _, raw := range items {
		body, err := doc.ParseObject([]byte(raw))
		if err != nil {
			continue
		}
		r := role(doc.String(body, "role"))
		if r != vip && r != moderator {
			continue
		}
		login := normalizeLogin(textField(body, "username"))
		if login == "" {
			login = normalizeLogin(textField(body, "userID"))
		}
		if login == "" || seen[r][login] {
			continue
		}
		seen[r][login] = true
		users[r] = append(users[r], login)
	}
	var out []string
	for _, r := range []role{vip, moderator} {
		label := "VIP"
		if r == moderator {
			label = "moderator"
		}
		if n := len(users[r]); n > compressionThreshold {
			out = append(out, fmt.Sprintf("%d users were removed from %s", n, label))
			continue
		}
		for _, login := range users[r] {
			out = append(out, "@"+login+" has been removed from "+label)
		}
	}
	return out, len(users[vip]) + len(users[moderator])
}

// Flush acknowledges a complete batch only. A partial failure leaves the
// source list intact, so the next flush replays both roles in VIP-first order.
func (c *Client) Flush(ctx context.Context, channel string) (int, error) {
	items, err := c.pending.list(ctx, channel)
	if err != nil || len(items) == 0 {
		return 0, err
	}
	texts, total := messages(items)
	for _, text := range texts {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if err := c.send(ctx, channel, text); err != nil {
			return 0, err
		}
	}
	if err := c.pending.acknowledge(ctx, channel, items); err != nil {
		return 0, err
	}
	return total, nil
}
