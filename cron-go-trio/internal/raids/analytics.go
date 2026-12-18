package raids

import (
	"context"
	"errors"
	"fmt"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	maxMetric = 1e15
	repair    = 15 * time.Minute
	lease     = time.Minute
)

type Analytics struct {
	env                      *core.Env
	clock                    core.Clock
	history, summary, events *mongo.Collection
}

func NewAnalytics(db *mongo.Database, env *core.Env) *Analytics {
	return &Analytics{env: env, clock: env.Clock, history: journal(db, histories), summary: db.Collection(summaries), events: db.Collection("domain_events")}
}

func (a *Analytics) Health(ctx context.Context) (core.Health, error) {
	now := a.clock.Now()
	due := M{"nextRefreshAt": dueAt(now)}
	index := bson.D{{Key: "nextRefreshAt", Value: 1}, {Key: "leaseUntil", Value: 1}}
	probe, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	n, err := a.summary.CountDocuments(probe, due, options.Count().SetHint(index))
	cancel()
	if err != nil {
		return nil, err
	}
	health := core.Health{"backlog_channels": min(n, int64(maxMetric)), "oldest_due_age_ms": nil}
	if n == 0 {
		return health, nil
	}
	probe, cancel = context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	row, err := one(a.summary.FindOne(probe, due, options.FindOne().SetProjection(M{"_id": 0, "nextRefreshAt": 1}).SetSort(M{"nextRefreshAt": 1}).SetHint(index)))
	if err != nil || row == nil {
		return health, err
	}
	oldest, ok := row["nextRefreshAt"].(bson.DateTime)
	if !ok {
		return nil, errProjection
	}
	health["oldest_due_age_ms"] = min(max(now.UnixMilli()-int64(oldest), 0), int64(maxMetric))
	return health, nil
}

func timed(phases core.Phases, key string, fn func() error) error {
	start := time.Now()
	defer func() { phases[key] = min(maxMetric, phases[key]+float64(time.Since(start))/float64(time.Millisecond)) }()
	return fn()
}

// Project uses a fixed business instant for the pass. Ownership always uses
// the moving process clock, including while a slow aggregation is running.
func (a *Analytics) Project(ctx context.Context, now time.Time) (out core.Outcome, err error) {
	now = now.UTC().Truncate(time.Millisecond)
	out.Phases = core.Phases{}
	owner := doc.NewUUID()
	var state M
	defer func() {
		if err != nil {
			err = fmt.Errorf("Raid analytics projection failed: %w", err)
		}
	}()
	err = timed(out.Phases, "claimMs", func() error {
		wall := a.clock.Now()
		var e error
		state, e = one(a.summary.FindOneAndUpdate(ctx, M{"nextRefreshAt": dueAt(now), "leaseUntil": dueAt(wall)},
			M{"$set": M{"owner": owner, "leaseUntil": wall.Add(lease)}},
			options.FindOneAndUpdate().SetSort(M{"nextRefreshAt": 1}).SetReturnDocument(options.After)))
		return e
	})
	if err != nil || state == nil {
		return out, err
	}
	finish := core.BeginWorkerItem(a.env, date(state["nextRefreshAt"]))
	defer func() { finish(err) }()
	out.Ready = true
	p := &projection{Analytics: a, now: now, id: str(state["_id"]), owner: owner, phases: out.Phases}
	stop := p.heartbeat(ctx)
	defer func() {
		releaseErr := timed(out.Phases, "releaseMs", func() error {
			stop()
			return set(ctx, a.summary, M{"_id": state["_id"], "owner": owner}, M{"leaseUntil": epoch})
		})
		if err == nil {
			err = releaseErr
		}
	}()
	if p.id == "" {
		err = errProjection
	} else {
		out.Events, err = p.project(ctx, state)
	}
	if err != nil {
		_ = set(ctx, a.summary, p.publishFilter(state), M{"error": true, "nextRefreshAt": a.clock.Now().Add(30 * time.Second)})
	}
	return out, err
}

func previousRefresh(state M) M {
	previous := doc.Map(state, "rustRefresh")
	if doc.Float(previous, "version") != 1 || state["payload"] == nil {
		return nil
	}
	return previous
}

func needsSource(state, previous M, changed bool, now time.Time) bool {
	next := date(previous["nextSourceAt"])
	return state["rustPending"] == true || state["error"] == true || changed || previous == nil ||
		!date(previous["dirtyAt"]).Equal(date(state["dirtyAt"])) || (!next.IsZero() && !next.After(now)) ||
		(state["dirtyAt"] != nil && date(state["nextRefreshAt"]).Equal(date(state["dirtyAt"])))
}

func refreshState(state, previous M, source sourceState, counts followCounts, now time.Time) (M, time.Time) {
	var nextRepair time.Time
	if source.windows {
		nextRepair = date(previous["nextRepairAt"])
		if nextRepair.IsZero() || (!nextRepair.After(now) && !counts.pending) {
			nextRepair = now.Add(repair)
		}
	}
	next := earliest(source.next, nextRepair, counts.open)
	if counts.pending {
		next = now
	}
	return M{"version": 1, "fingerprint": source.fingerprint, "nextSourceAt": dateValue(source.next),
		"nextRepairAt": dateValue(nextRepair), "nextOpenAt": dateValue(counts.open), "dirtyAt": state["dirtyAt"], "hasFollowWindows": source.windows}, next
}

func (p *projection) project(ctx context.Context, state M) (int, error) {
	counts, err := p.refreshCounts(ctx)
	if err != nil {
		return 0, err
	}
	previous := previousRefresh(state)
	source := sourceState{str(previous["fingerprint"]), date(previous["nextSourceAt"]), previous["hasFollowWindows"] == true}
	if needsSource(state, previous, counts.changed, p.now) {
		source, err = p.scan(ctx)
		if err != nil {
			return 0, err
		}
	}
	var payload M
	if previous == nil || previous["fingerprint"] != source.fingerprint {
		candidate, err := p.payload(ctx)
		if err != nil {
			return 0, err
		}
		if !samePayload(doc.Map(state, "payload"), candidate) {
			payload = candidate
		}
	}
	refresh, next := refreshState(state, previous, source, counts, p.now)
	published := 0
	err = timed(p.phases, "publishMs", func() error {
		if err := p.assertOwner(ctx); err != nil {
			return err
		}
		values := M{"rustRefresh": refresh, "error": false, "rustPending": false}
		if payload != nil {
			values["payload"] = payload
			values["updatedAt"] = p.now
		}
		update := M{"$set": values}
		if next.IsZero() {
			update["$unset"] = M{"nextRefreshAt": ""}
		} else {
			values["nextRefreshAt"] = next
		}
		result, err := p.summary.UpdateOne(ctx, p.publishFilter(state), update)
		if err != nil {
			return err
		}
		// A producer can supersede this pass without taking its lease.
		if result.MatchedCount == 0 {
			return p.assertOwner(ctx)
		}
		if payload != nil {
			published = 1
		}
		return nil
	})
	return published, err
}

func (p *projection) scan(ctx context.Context) (sourceState, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cursor, err := p.history.Find(ctx, M{"channelID": p.id, "expiresAt": activeAt(p.now)},
		options.Find().SetSort(latestFirst()).SetBatchSize(100).SetProjection(M{
			"_id": 1, "direction": 1, "peerID": 1, "peerLogin": 1, "peerName": 1, "viewers": 1,
			"occurredAt": 1, "expiresAt": 1, "followsAfter": 1, "followWindowEnd": 1}))
	if err != nil {
		return sourceState{}, err
	}
	defer cursor.Close(ctx)
	f := newFingerprint(p.now)
	for cursor.Next(ctx) {
		if err = f.add(cursor.Current); err != nil {
			return sourceState{}, err
		}
	}
	if err = cursor.Err(); err != nil {
		return sourceState{}, err
	}
	return f.finish(), nil
}

var errLost = errors.New("Raid analytics lease lost")
