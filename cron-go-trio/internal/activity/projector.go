package activity

import (
	"context"
	"errors"
	"math"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var errTimelineLease = errors.New("Timeline projection lease lost")

type activeBatch struct {
	Seq float64  `bson:"seq"`
	IDs []string `bson:"ids"`
}

type stateDoc struct {
	ID     string       `bson:"_id"`
	Seq    float64      `bson:"seq"`
	Active *activeBatch `bson:"active"`
}

type activityRow struct {
	ID         string        `bson:"_id"`
	ChannelID  string        `bson:"channelID"`
	SessionID  bson.ObjectID `bson:"session_id"`
	OccurredAt time.Time     `bson:"occurredAt"`
	Offset     float64       `bson:"offset"`
	Kind       string        `bson:"kind"`
	Key        string        `bson:"key"`
	Label      string        `bson:"label"`
	Actor      string        `bson:"actor"`
	ActorLabel string        `bson:"actorLabel"`
	Value      *float64      `bson:"value"`
	Outcome    string        `bson:"outcome"`
	Emotes     []Emote       `bson:"emotes"`
	ExpiresAt  time.Time     `bson:"expiresAt"`
}

// counters are the aggregate schema's numeric defaults (Mongoose fills the
// ones an upsert does not touch with 0).
var aggregateCounters = []string{"count", "messages", "commands", "emotes", "emoteMessages", "chatters", "failures",
	"redemptions", "follows", "subs", "bits", "raids"}

func bucketOf(offset float64) float64 { return math.Floor(offset / 300) }

const (
	// Re-read the checkpoint at least this often while warm and idle.
	stateRecheck = 30 * time.Second
	// A small warm batch is claimed, projected and acknowledged in one
	// ordered client bulk write of at most this many projection writes.
	warmWrites = 64
)

var errClaimConflict = errors.New("stream activity checkpoint changed")

// StreamProjector keeps one worker's confirmed checkpoint between passes.
// While warm it knows the checkpoint sequence, that no batch is active, and
// which distinct receipts exist; any failure or conflict makes it cold again.
type StreamProjector struct {
	env      *core.Env
	limit    int
	warm     bool
	lastSeq  float64
	checked  time.Time
	receipts receiptCache
	recent   receiptCache // advisory only: choose insert or guarded upsert for aggregate keys
}

// NewStreamProjector starts cold: its first pass reads authoritative state.
func NewStreamProjector(env *core.Env, limit int) *StreamProjector {
	return &StreamProjector{env: env, limit: max(1, min(1000, limit))}
}

func (p *StreamProjector) reset() {
	p.warm = false
	p.receipts.clear()
	p.recent.clear()
}

// ProjectStreamActivityBatch projects one fenced batch of the activity outbox
// from authoritative state. The batch membership is persisted before any
// write; a retry after a crash reuses its sequence and every aggregate
// applies a sequence at most once.
func ProjectStreamActivityBatch(ctx context.Context, env *core.Env, limit int) (int, error) {
	out, err := NewStreamProjector(env, limit).Pass(ctx)
	return out.Events, err
}

// streamPass is one pass. owner is fresh for every pass.
type streamPass struct {
	*StreamProjector
	db      *mongo.Database
	now     time.Time
	owner   string
	claimed bool          // a write that may have set owner was sent
	slots   chan struct{} // bounds concurrent bulk commands
}

type batch struct {
	seq  float64
	ids  []string
	rows []activityRow
	plan *plan
}

// Pass projects at most one batch. Ready asks for another pass at once: the
// batch was full, a replay skipped the pending queue, or the checkpoint moved.
func (p *StreamProjector) Pass(ctx context.Context) (core.Outcome, error) {
	db, err := DB(ctx, p.env, "stream-activity")
	if err != nil {
		p.reset()
		return core.Outcome{}, err
	}
	s := &streamPass{StreamProjector: p, db: db, now: Millis(p.env.Clock.Now()), owner: doc.NewUUID(), slots: make(chan struct{}, burstWorkers)}
	var out core.Outcome
	if p.warm {
		out, err = s.warmPass(ctx)
	} else {
		out, err = s.coldPass(ctx)
	}
	if errors.Is(err, errClaimConflict) {
		p.reset()
		return core.Outcome{Ready: true}, nil
	}
	if err != nil {
		p.reset()
		if s.claimed {
			// Owner-scoped: harmless after a takeover, and a replay need not wait for expiry.
			release(ctx, db.Collection(CollState), s.owned(), bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: epoch}}}})
		}
		return core.Outcome{}, err
	}
	return out, nil
}

func (s *streamPass) owned() bson.D {
	return bson.D{{Key: "_id", Value: ProjectorStateID}, {Key: "owner", Value: s.owner}}
}

// settle records a committed batch: the checkpoint and its receipts are now known.
func (s *streamPass) settle(seq float64, b *batch) {
	s.warm, s.lastSeq, s.checked = true, seq, s.now
	if b == nil {
		return
	}
	for i := range b.rows {
		core.WorkerWait(s.env, s.now, b.rows[i].OccurredAt)
	}
	for _, c := range b.plan.changes {
		s.recent.put(c.id, c.expiresAt)
	}
	for _, r := range b.plan.receipts {
		if r.counted || !r.persisted.IsZero() {
			s.receipts.put(r.id, r.persisted)
		}
	}
}

// coldPass reads authoritative state: it initializes the checkpoint, claims
// the lease, and replays an active batch before taking pending work.
func (s *streamPass) coldPass(ctx context.Context) (core.Outcome, error) {
	states := s.db.Collection(CollState)
	if _, err := states.UpdateOne(ctx, bson.D{{Key: "_id", Value: ProjectorStateID}},
		bson.D{{Key: "$setOnInsert", Value: bson.D{{Key: "seq", Value: int32(0)}, {Key: "leaseUntil", Value: epoch}, {Key: "active.ids", Value: bson.A{}}}}},
		options.UpdateOne().SetUpsert(true)); err != nil {
		return core.Outcome{}, err
	}
	var state stateDoc
	err := states.FindOneAndUpdate(ctx, bson.D{{Key: "_id", Value: ProjectorStateID}, {Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: s.now}}}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "owner", Value: s.owner}, {Key: "leaseUntil", Value: Millis(s.env.Clock.Now()).Add(projectionLease)}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&state)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return core.Outcome{}, nil // another worker holds the lease: back off
	}
	if err != nil {
		return core.Outcome{}, err
	}
	s.claimed = true
	if active := state.Active; active != nil && len(active.IDs) > 0 {
		rows, err := s.load(ctx, active.IDs)
		if err != nil {
			return core.Outcome{}, err
		}
		b := &batch{seq: active.Seq, ids: active.IDs, rows: rows, plan: planBatch(rows)}
		if err := s.finish(ctx, b); err != nil {
			return core.Outcome{}, err
		}
		s.settle(state.Seq, b)
		return core.Outcome{Events: len(rows), Ready: true}, nil
	}
	rows, more, err := s.pending(ctx)
	if err != nil {
		return core.Outcome{}, err
	}
	if len(rows) == 0 {
		release(ctx, states, s.owned(), bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: epoch}}}})
		s.settle(state.Seq, nil)
		return core.Outcome{}, nil
	}
	b := newBatch(state.Seq+1, rows)
	saved, err := states.UpdateOne(ctx, s.owned(), bson.D{{Key: "$set", Value: bson.D{
		{Key: "active", Value: bson.D{{Key: "seq", Value: Num(b.seq)}, {Key: "ids", Value: b.ids}}},
		{Key: "seq", Value: Num(b.seq)}}}})
	if err != nil {
		return core.Outcome{}, err
	}
	if saved.MatchedCount == 0 {
		return core.Outcome{}, errTimelineLease
	}
	if err := s.finish(ctx, b); err != nil {
		return core.Outcome{}, err
	}
	s.settle(b.seq, b)
	return core.Outcome{Events: len(rows), Ready: more}, nil
}

// warmPass needs one read when idle and, for a small batch, one ordered
// write. The claim in that write fails unless the checkpoint is unchanged.
func (s *streamPass) warmPass(ctx context.Context) (core.Outcome, error) {
	rows, more, err := s.pending(ctx)
	if err != nil {
		return core.Outcome{}, err
	}
	if len(rows) == 0 {
		if s.now.Sub(s.checked) < stateRecheck {
			return core.Outcome{}, nil
		}
		// Notice an abandoned batch or another projector while idle, without writing.
		ok, err := Exists(ctx, s.db.Collection(CollState), bson.D{{Key: "_id", Value: ProjectorStateID}, {Key: "seq", Value: Num(s.lastSeq)},
			{Key: "active.ids.0", Value: bson.D{{Key: "$exists", Value: false}}}}, time.Second)
		if err != nil {
			return core.Outcome{}, err
		}
		if !ok {
			return core.Outcome{}, errClaimConflict
		}
		s.checked = s.now
		return core.Outcome{}, nil
	}
	b := newBatch(s.lastSeq+1, rows)
	if len(b.plan.changes)+len(b.plan.receipts) <= warmWrites {
		err = s.warmBulk(ctx, b)
	} else {
		err = s.warmClaim(ctx, b)
		if err == nil {
			err = s.finish(ctx, b)
		}
	}
	if err != nil {
		return core.Outcome{}, err
	}
	s.settle(b.seq, b)
	return core.Outcome{Events: len(rows), Ready: more}, nil
}

func newBatch(seq float64, rows []activityRow) *batch {
	ids := make([]string, len(rows))
	for i := range rows {
		ids[i] = rows[i].ID
	}
	return &batch{seq: seq, ids: ids, rows: rows, plan: planBatch(rows)}
}

// pending reads up to limit unprocessed rows oldest first, plus one to learn
// whether more are waiting.
func (s *streamPass) pending(ctx context.Context) ([]activityRow, bool, error) {
	ctx, cancel := withMax(ctx, 2*time.Second)
	defer cancel()
	cursor, err := s.db.Collection(CollActivity).Find(ctx, bson.D{{Key: "processed", Value: false}, {Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: s.now}}}},
		options.Find().SetSort(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 1}}).SetLimit(int64(s.limit+1)).
			SetBatchSize(int32(s.limit+1)).SetProjection(bson.D{{Key: "processed", Value: 0}, {Key: "dashboardProcessed", Value: 0}}))
	if err != nil {
		return nil, false, err
	}
	var rows []activityRow
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, false, err
	}
	more := len(rows) > s.limit
	if more {
		rows = rows[:s.limit]
	}
	return rows, more, nil
}

// load reads a persisted batch by membership, processed or not, in the
// pending query's order.
func (s *streamPass) load(ctx context.Context, ids []string) ([]activityRow, error) {
	cursor, err := s.db.Collection(CollActivity).Find(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
		options.Find().SetBatchSize(int32(min(len(ids), 100000))))
	if err != nil {
		return nil, err
	}
	var rows []activityRow
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, err
	}
	sortRows(rows)
	return rows, nil
}

// StreamActivityHealth is the read-only backlog probe for the admin card.
func StreamActivityHealth(ctx context.Context, env *core.Env, now time.Time) (core.Health, error) {
	db, err := DB(ctx, env, "stream-activity")
	if err != nil {
		return nil, err
	}
	probe, cancel := withMax(ctx, time.Second)
	defer cancel()
	var pending struct {
		OccurredAt time.Time `bson:"occurredAt"`
	}
	hasPending := true
	err = db.Collection(CollActivity).FindOne(probe, bson.D{{Key: "processed", Value: false}, {Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}}},
		options.FindOne().SetSort(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 1}}).
			SetProjection(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 0}})).Decode(&pending)
	if errors.Is(err, mongo.ErrNoDocuments) {
		hasPending, err = false, nil
	}
	if err != nil {
		return nil, err
	}
	probe2, cancel2 := withMax(ctx, time.Second)
	defer cancel2()
	var state struct {
		Seq    *float64 `bson:"seq"`
		Active *struct {
			IDs []string `bson:"ids"`
		} `bson:"active"`
	}
	hasState := true
	err = db.Collection(CollState).FindOne(probe2, bson.D{{Key: "_id", Value: ProjectorStateID}},
		options.FindOne().SetProjection(bson.D{{Key: "seq", Value: 1}, {Key: "active.ids", Value: 1}, {Key: "_id", Value: 0}})).Decode(&state)
	if errors.Is(err, mongo.ErrNoDocuments) {
		hasState, err = false, nil
	}
	if err != nil {
		return nil, err
	}
	health := core.Health{"pending_work": hasPending, "oldest_pending_age_ms": nil, "checkpoint_seq": nil, "active_batch_events": nil}
	if hasPending {
		health["oldest_pending_age_ms"] = math.Max(0, float64(now.UnixMilli()-pending.OccurredAt.UnixMilli()))
	}
	if hasState {
		if state.Seq != nil {
			health["checkpoint_seq"] = *state.Seq
		}
		events := 0.0
		if state.Active != nil {
			events = float64(len(state.Active.IDs))
		}
		health["active_batch_events"] = events
	}
	return health, nil
}
