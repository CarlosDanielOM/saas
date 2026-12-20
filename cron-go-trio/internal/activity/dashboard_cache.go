package activity

import (
	"context"
	"encoding/json"
	"maps"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Count both ranking keys and catalog bytes. The cache is disposable:
// dropping an entry makes the next refresh load the authoritative dailies.
const (
	maxDashboardChannels = 2048
	maxDashboardWeight   = 100000
)

type summaryHeader struct {
	ID      string    `bson:"_id"`
	Owner   string    `bson:"owner"`
	Updated time.Time `bson:"updatedAt"`
	Dirty   time.Time `bson:"dirtyAt"`
	Error   bool      `bson:"error"`
}

type dashboardEntry struct {
	summaryHeader
	ranks   *dashboardRanks
	raw     string
	catalog cachedCatalog
	status  string
	pending bool
	predict bool
	weight  int
}

func (d *Dashboard) forget(id string) {
	if old := d.entries[id]; old != nil {
		d.weight -= old.weight
		delete(d.entries, id)
	}
}

func (d *Dashboard) remember(e *dashboardEntry) {
	d.forget(e.ID)
	e.weight = e.ranks.size() + len(e.catalog.Emotes) + len(e.raw)/128
	if e.weight > maxDashboardWeight/4 || e.ranks.streamed {
		return
	}
	// A keepalive stamp is not user activity. Prefer current-day entries
	// with recent dirty timestamps to channels refreshed only on a timer.
	for len(d.entries) >= maxDashboardChannels || d.weight+e.weight > maxDashboardWeight {
		var victim *dashboardEntry
		for _, old := range d.entries {
			if old.Updated.Before(DayStart(e.Updated)) {
				victim = old
				break
			}
			if old.Dirty.Before(e.Dirty) && (victim == nil || old.Dirty.Before(victim.Dirty)) {
				victim = old
			}
		}
		if victim == nil {
			return
		}
		d.forget(victim.ID)
	}
	e.predict = true
	d.entries[e.ID] = e
	d.weight += e.weight
}

func (e *dashboardEntry) usable(at time.Time) bool {
	if e == nil || e.Dirty.IsZero() || e.Dirty.After(e.Updated) || e.Updated.After(at) || !DayStart(e.Updated).Equal(DayStart(at)) {
		return false
	}
	exp := e.ranks.minExpiry()
	return exp.IsZero() || exp.After(at)
}

func (p *dashboardPass) readDue(ctx context.Context, at time.Time, limit int) error {
	c, cancel := withMax(ctx, 2*time.Second)
	defer cancel()
	cur, err := p.db.Collection(CollSummary).Find(c,
		bson.M{"nextRefreshAt": bson.M{"$lte": at}, "leaseUntil": bson.M{"$lte": at}},
		options.Find().SetSort(bson.D{{Key: "nextRefreshAt", Value: 1}}).SetLimit(int64(limit+1)).SetBatchSize(int32(limit+1)).
			SetProjection(summaryProjection))
	if err != nil {
		return err
	}
	p.due = nil
	if err := cur.All(c, &p.due); err != nil {
		return err
	}
	if len(p.due) > limit {
		p.more = true
		p.due = p.due[:limit]
	}
	return nil
}

var summaryProjection = bson.M{"_id": 1, "updatedAt": 1, "dirtyAt": 1, "owner": 1, "error": 1}

func (d *Dashboard) predict(at time.Time) []string {
	var ids []string
	for id, e := range d.entries {
		if e.predict && !e.Updated.Add(time.Minute).After(at) {
			ids = append(ids, id)
			e.predict = false
			if len(ids) == summaryLimit {
				break
			}
		}
	}
	return ids
}

func (d *Dashboard) readCatalogs(ctx context.Context, ids []string) map[string]string {
	result := make(map[string]string, len(ids))
	if !d.batchCatalogs || len(ids) == 0 || d.env.Redis == nil {
		return result
	}
	c, cancel := withMax(ctx, 2*time.Second)
	defer cancel()
	redis, err := d.env.Redis.Client(c, "ChannelEmotes")
	if err != nil {
		return result
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = "twitch:" + id + ":emote-catalog:v1"
	}
	values, err := redis.MGet(c, keys...).Result()
	if err == nil {
		for i, val := range values {
			result[ids[i]], _ = val.(string)
		}
	}
	return result
}

func (p *dashboardPass) fillCatalogs(ctx context.Context, changes map[string][]*dailyChange) {
	if !p.batchCatalogs {
		return
	}
	var ids []string
	for _, r := range p.due {
		if _, ok := p.raw[r.ID]; !ok && changes[r.ID] == nil {
			ids = append(ids, r.ID)
		}
	}
	for id := range changes {
		if _, ok := p.raw[id]; !ok {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}
	extra := p.readCatalogs(ctx, ids)
	if p.raw == nil {
		p.raw = extra
	} else {
		maps.Copy(p.raw, extra)
	}
}

// Even an identical cache value can cross an age boundary between passes.
// Only reuse decoded JSON after comparing the complete current Valkey value.
func (p *dashboardPass) catalogAt(e *dashboardEntry, at time.Time) (EmoteCatalog, bool) {
	if !p.batchCatalogs {
		return EmoteCatalog{}, false
	}
	if !channelDigits.MatchString(e.ID) {
		return unavailableCatalog(), true
	}
	raw := p.raw[e.ID]
	if raw == "" {
		return EmoteCatalog{}, false
	}
	if e.raw != raw {
		var row cachedCatalog
		if json.Unmarshal([]byte(raw), &row) != nil || !validCached(raw, row) {
			return EmoteCatalog{}, false
		}
		e.raw, e.catalog = raw, row
	}
	if e.catalog.RetryAt <= float64(at.UnixMilli()) {
		return EmoteCatalog{}, false
	}
	return e.catalog.view(at), true
}
