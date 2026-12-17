package ledger

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"sync"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
)

// Each direction shares one limiter across queued syncs and the daily sweep.
type limiter struct {
	mu       sync.Mutex
	last     time.Time
	interval time.Duration
}

func (l *limiter) wait(ctx context.Context, clock core.Clock) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if d := l.last.Add(l.interval).Sub(clock.Now()); !l.last.IsZero() && d > 0 {
		if err := clock.Sleep(ctx, d); err != nil {
			return err
		}
	}
	l.last = clock.Now()
	return nil
}

type peer struct {
	id, login, name string
	at              time.Time
}

type page struct {
	entries []peer
	cursor  string
	total   int
}

func (c *Client) fetch(ctx context.Context, id string, d direction, cursor string) (page, error) {
	if err := c.limits[d].wait(ctx, c.clock); err != nil {
		return page{}, err
	}
	endpoint, param, prefix, fallback := "followers", "broadcaster_id", "user_", "Failed to fetch followers for "+id
	if d == outgoing {
		endpoint, param, prefix, fallback = "followed", "user_id", "broadcaster_", "Failed to fetch channels followed by "+id
	}
	query := url.Values{param: {id}, "first": {"100"}}
	fields := core.Fields{"cursor": nil}
	if cursor != "" {
		query.Set("after", cursor)
		fields["cursor"] = cursor
	}
	resp, err := c.api.HelixStreamer(ctx, id, twitch.Request{
		Worker: "follow_ledger", Operation: "fetch_" + endpoint + "_page", Path: "channels/" + endpoint, Query: query, Context: fields,
	})
	if err != nil {
		var h *twitch.HelixError
		if errors.As(err, &h) {
			return page{}, errors.New(cmp.Or(h.Message, "Unknown error"))
		}
		return page{}, err
	}
	body, err := doc.ParseObject(resp.Body)
	if err != nil {
		return page{}, err
	}
	if !resp.OK() || doc.Truthy(doc.Get(body, "error")) {
		return page{}, errors.New(cmp.Or(doc.String(body, "message"), fallback))
	}
	p := page{total: int(doc.Int(body, "total")), cursor: doc.String(body, "pagination.cursor")}
	for _, row := range doc.Array(body, "data") {
		user := doc.Trimmed(row, prefix+"id")
		if user == "" {
			continue
		}
		at, ok := doc.ParseISO(doc.Trimmed(row, "followed_at"))
		if !ok {
			at = doc.JSTime(c.clock.Now())
		}
		p.entries = append(p.entries, peer{user, doc.Trimmed(row, prefix+"login"), doc.Trimmed(row, prefix+"name"), at})
	}
	return p, nil
}
