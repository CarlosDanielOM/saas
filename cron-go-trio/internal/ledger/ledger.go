// Package ledger synchronizes both sides of Twitch's follow graph.
package ledger

import (
	"context"
	"sync"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type provider interface {
	Account(context.Context, string) (*twitch.Account, error)
	StreamerCredential(context.Context, string, twitch.Secret) (twitch.Credential, error)
	HelixStreamer(context.Context, string, twitch.Request) (*twitch.Response, error)
}

type Client struct {
	api    provider
	db     storage
	clock  core.Clock
	batch  int
	limits [2]limiter
}

func New(db *mongo.Database, api *twitch.Client, clock core.Clock, batch int, interval time.Duration) *Client {
	c := &Client{api: api, db: mongoStore{db.Collection("follow_relationship_ledgers")}, clock: clock, batch: max(1, batch)}
	for i := range c.limits {
		c.limits[i].interval = max(time.Second, interval)
	}
	return c
}

type direction int

const (
	incoming direction = iota
	outgoing
)

func (d direction) reverse() direction { return 1 - d }

func (d direction) peer() string {
	if d == incoming {
		return "follower"
	}
	return "followed"
}

func (d direction) reason() string {
	if d == incoming {
		return "missing_in_followers_scan"
	}
	return "missing_in_following_scan"
}

type Stats struct {
	TotalFromAPI  int `json:"totalFromApi"`
	Requests      int `json:"requests"`
	Pages         int `json:"pages"`
	ActiveUpserts int `json:"activeUpserts"`
	EndedCount    int `json:"endedCount"`
}

type Result struct {
	Error     bool   `json:"error"`
	Message   string `json:"message"`
	ChannelID string `json:"channelID"`
	Stats
}

type scanResult struct {
	Stats
	failure string
	err     error
}

// Sync waits for both scans even on failure. Only a complete scan of a
// direction can end missing relationships in that direction.
func (c *Client) Sync(ctx context.Context, channel string) Result {
	id := doc.TrimSpace(channel)
	result := Result{Error: true, ChannelID: id}
	if id == "" {
		result.ChannelID = channel
		result.Message = "Invalid channel ID"
		return result
	}
	account, _ := c.api.Account(ctx, id)
	login := ""
	if account != nil {
		login = doc.TrimSpace(account.Name)
	}
	if _, err := c.api.StreamerCredential(ctx, id, ""); err != nil {
		result.Message = err.Error()
		return result
	}
	var scans [2]scanResult
	var group sync.WaitGroup
	for d := incoming; d <= outgoing; d++ {
		group.Go(func() { scans[d] = c.scan(ctx, id, login, d) })
	}
	group.Wait()
	for _, s := range scans {
		if s.err != nil {
			result.Message = s.err.Error()
			return result
		}
	}
	for _, s := range scans {
		result.TotalFromAPI += s.TotalFromAPI
		result.Requests += s.Requests
		result.Pages += s.Pages
		result.ActiveUpserts += s.ActiveUpserts
		result.EndedCount += s.EndedCount
		if result.Message == "" {
			result.Message = s.failure
		}
	}
	if result.Message != "" {
		return result
	}
	if err := c.reconcile(ctx, id); err != nil {
		result.Stats = Stats{}
		result.Message = err.Error()
		return result
	}
	result.Error = false
	result.Message = "Follow ledger sync completed"
	return result
}

func (c *Client) scan(ctx context.Context, id, login string, d direction) scanResult {
	var result scanResult
	seen := map[string]bool{}
	cursors := map[string]bool{}
	cursor := ""
	for {
		result.Requests++
		p, err := c.fetch(ctx, id, d, cursor)
		if err != nil {
			result.failure = err.Error()
			return result
		}
		result.Pages++
		result.TotalFromAPI = max(result.TotalFromAPI, p.total)
		if err := c.upsert(ctx, id, login, d, p.entries, seen); err != nil {
			result.err = err
			return result
		}
		result.ActiveUpserts += len(p.entries)
		cursor = p.cursor
		if cursor == "" {
			break
		}
		if cursors[cursor] {
			result.failure = "Repeated Twitch pagination cursor"
			return result
		}
		cursors[cursor] = true
	}
	result.EndedCount, result.err = c.endMissing(ctx, id, d, seen)
	return result
}

func active(id string, d direction) bson.M {
	return bson.M{"platform": "twitch", "status": "active", d.reverse().peer() + "_id": id}
}
