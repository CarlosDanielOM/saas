package domain

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Inject script responses without opening a socket. Check the actual binary
// arguments and state transitions on both sides of each CAS.
type deliveryScripts struct {
	redis.Scripter
	run func(string, []string, []any) *redis.Cmd
	get func(string, string) *redis.StringCmd
}

func (s deliveryScripts) EvalSha(_ context.Context, sha string, keys []string, args ...any) *redis.Cmd {
	return s.run(sha, keys, args)
}
func (s deliveryScripts) HGet(_ context.Context, key, field string) *redis.StringCmd {
	return s.get(key, field)
}

func TestQueueBinaryLeaseSequence(t *testing.T) {
	e := followEvent()
	row := initial("test", e, e.JournaledAt)
	id := bson.NewObjectID()
	const precise = int64(1<<60 + 1)
	row["_id"], row["legacyCounter"] = id, precise
	raw, err := bson.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	item, err := queueSnapshot(nil, string(raw))
	if err != nil {
		t.Fatal(err)
	}
	ctx := withQueueItem(t.Context(), item)
	if _, err := queuedDelivery(ctx, "other", e); err == nil {
		t.Fatal("wrong consumer")
	}
	d, err := queuedDelivery(ctx, "test", e)
	if err != nil || d.ID != id {
		t.Fatal(d, err)
	}

	clock := &testClock{now: e.JournaledAt}
	q := newValkeyQueue(nil, "testdb")
	s := Store{queue: q, env: &core.Env{Clock: clock}, Lease: time.Minute, MaxAttempts: 5}
	expected := string(raw)
	var due any
	var deadline int64
	var responseErr error
	changed := int64(0)
	q.client = deliveryScripts{run: func(sha string, keys []string, args []any) *redis.Cmd {
		if sha != mutateRow.Hash() || !slices.Equal(keys, []string{q.prefix + "rows", q.prefix + "dirty", q.prefix + "due:test"}) ||
			args[0] != "test:"+e.ID.Hex() || args[1] != expected || args[3] != due || args[4] != deadline {
			t.Fatal("wrong CAS identity, snapshot, due time or lease fence")
		}
		if changed == 1 && responseErr == nil {
			expected = args[2].(string)
		}
		return redis.NewCmdResult(changed, responseErr)
	}}

	deadline = clock.Now().Add(s.Lease).UnixMilli()
	due = deadline
	if _, err = s.claim(ctx, d, clock.Now()); !errors.Is(err, mongo.ErrNoDocuments) || item.raw != expected || item.d.Attempts != 0 {
		t.Fatal("stale claim changed the snapshot", err)
	}
	changed = 1
	claim, err := s.claim(ctx, d, clock.Now())
	if err != nil || claim.Token == nil || *claim.Token == "" || claim.Attempts != 1 || claim.FirstAttempt == nil ||
		!claim.FirstAttempt.Equal(clock.Now()) || claim.LockedUntil.UnixMilli() != deadline || item.raw != expected {
		t.Fatal("claim", err)
	}
	clock.set(clock.Now().Add(20 * time.Second))
	due = clock.Now().Add(s.Lease).UnixMilli()
	until, err := s.renew(ctx, id, Lease{Token: *claim.Token}, clock.Now())
	if err != nil || until.UnixMilli() != due || item.raw != expected || item.d.Attempts != 1 {
		t.Fatal("renewal", err)
	}

	deadline = until.UnixMilli()
	set, refund := outcome(e, Missing("owner:pending"), 1, 5, clock.Now(), 12)
	due = set["nextAttemptAt"].(time.Time).UnixMilli()
	guard := fence(id, *claim.Token, clock.Now())
	responseErr = errors.New("write reply lost")
	if ok, err := s.update(ctx, guard, set, refund); ok || !errors.Is(err, responseErr) || item.raw != expected || item.d.Attempts != 1 {
		t.Fatal("failed write advanced local state", err)
	}
	responseErr = nil
	if ok, err := s.update(ctx, guard, set, refund); !ok || err != nil || item.d.Attempts != 0 || item.d.Status != "retry" || item.d.Token != nil {
		t.Fatal("refund", err)
	}
	if _, err = s.claim(ctx, item.d, clock.Now()); !errors.Is(err, mongo.ErrNoDocuments) {
		t.Fatal("early retry", err)
	}
	clock.set(item.d.NextAttempt)
	deadline = clock.Now().Add(s.Lease).UnixMilli()
	due = deadline
	retry, err := s.claim(ctx, item.d, clock.Now())
	if err != nil || retry.Token == nil || *retry.Token == *claim.Token || !retry.FirstAttempt.Equal(e.JournaledAt) {
		t.Fatal("retry", err)
	}
	due = ""
	stop, cancel := context.WithCancel(ctx)
	cancel()
	if ok, err := s.update(stop, fence(id, *retry.Token, clock.Now()), baseResult("succeeded", clock.Now(), 1), false); ok || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled context wrote a result", err)
	}
	write, finish := finishWrite(stop)
	defer finish()
	if end, _ := write.Deadline(); end.Before(retry.LockedUntil) {
		deadline = end.UnixMilli()
	}
	if ok, err := s.update(write, fence(id, *retry.Token, clock.Now()), baseResult("succeeded", clock.Now(), 1), false); !ok || err != nil {
		t.Fatal("shutdown completion", err)
	}
	saved, err := queueSnapshot(nil, expected)
	if err != nil || !saved.terminal() || saved.Doc["legacyCounter"] != precise || saved.Doc["_id"] != id ||
		saved.Doc["expiresAt"] != bson.NewDateTimeFromTime(e.ExpiresAt) || saved.Doc["eventID"] != e.ID || saved.Doc["eventKey"] != e.EventKey {
		t.Fatal("terminal receipt lost BSON fields", err)
	}
}

func TestQueueAvailabilityAndJournalFences(t *testing.T) {
	e := followEvent()
	now := e.JournaledAt
	id := bson.NewObjectID()
	row := initial("test", e, now)
	row["_id"], row["status"], row["leaseToken"], row["attempts"] = id, "processing", "owner", 5
	row["lockedUntil"], row["nextAttemptAt"] = now, now.Add(time.Second)
	item, err := encodeItem(row)
	if err != nil {
		t.Fatal(err)
	}
	if item.due() != now.Add(time.Second).UnixMilli() || item.matches(available(id, now), now) ||
		item.matches(fence(id, "owner", now), now) || item.matches(fence(id, "other", now.Add(-time.Second)), now.Add(-time.Second)) {
		t.Fatal("future retry, expired lease or wrong token admitted")
	}
	now = now.Add(time.Second)
	f := available(id, now)
	f["attempts"] = bson.M{"$lt": 5}
	if item.matches(f, now) {
		t.Fatal("attempt budget exceeded")
	}
	f["attempts"] = bson.M{"$gte": 5}
	if !item.matches(f, now) {
		t.Fatal("interrupted lease cannot be retired")
	}
	f = available(id, now)
	token := "owner"
	f["status"], f["leaseToken"] = "processing", &token
	if !item.matches(f, now) {
		t.Fatal("exact missing-journal fence rejected")
	}
	token = "changed"
	if item.matches(f, now) {
		t.Fatal("wrong token accepted")
	}
	token = "owner"
	f["status"] = "pending"
	if item.matches(f, now) {
		t.Fatal("wrong status accepted")
	}
}

func TestQueueBatchAndArchiveArguments(t *testing.T) {
	e := followEvent()
	now := e.JournaledAt
	q := newValkeyQueue(nil, "sandbox")
	const prefix = "domain-events:v1:sandbox:"
	row := initial("test", e, now)
	row["replayCount"], row["nextAttemptAt"], row["status"] = int32(3), now.Add(time.Minute), "retry"
	field := "test:" + e.ID.Hex()
	var raw string
	discard := false
	q.client = deliveryScripts{run: func(sha string, keys []string, args []any) *redis.Cmd {
		if keys[0] != prefix+"rows" {
			t.Fatal("unscoped key")
		}
		switch sha {
		case enqueueRows.Hash():
			if keys[3] != prefix+"due:test" || args[0] != false || args[1] != field || args[3] != now.Add(time.Minute).UnixMilli() || args[4] != int64(3) {
				t.Fatal("replay seed")
			}
			raw = args[2].(string)
		case readRows.Hash():
			if keys[1] != prefix+"dirty" || args[0] != "+inf" || args[1] != queueBatch {
				t.Fatal("unbounded read")
			}
			return redis.NewCmdResult([]any{field, raw}, nil)
		case retireRows.Hash():
			if args[0] != field || args[1] != raw || args[2] != discard || keys[3] != prefix+"due:test" {
				t.Fatal("incorrect retirement")
			}
		default:
			t.Fatal("unexpected script")
		}
		return redis.NewCmdResult(int64(1), nil)
	}}
	if n, err := q.enqueue(t.Context(), []bson.M{row}, false); n != 1 || err != nil || has(row, "_id") {
		t.Fatal("seed mutated caller", err)
	}
	items, err := q.dirty(t.Context(), queueBatch+1)
	if err != nil || len(items) != 1 || items[0].d.ID.IsZero() {
		t.Fatal("dirty read", err)
	}
	if err = q.archived(t.Context(), items); err != nil {
		t.Fatal(err)
	}
	discard = true
	if err = q.discard(t.Context(), items); err != nil {
		t.Fatal(err)
	}
}

func TestQueueCheckpointAndReadFailures(t *testing.T) {
	q := newValkeyQueue(nil, "testdb")
	ctx := t.Context()
	e := followEvent()
	failure := errors.New("Valkey unavailable")
	var reply string
	var readErr error = redis.Nil
	q.client = deliveryScripts{
		get: func(key, field string) *redis.StringCmd {
			if key != q.prefix+"checkpoints" || field != "test:"+e.Topic {
				t.Fatal("wrong checkpoint key")
			}
			return redis.NewStringResult(reply, readErr)
		},
		run: func(sha string, keys []string, args []any) *redis.Cmd {
			switch sha {
			case advanceCheckpoint.Hash():
				if keys[0] != q.prefix+"checkpoints" || args[0] != "test:"+e.Topic || args[1] != e.ID.Hex() {
					t.Fatal("wrong checkpoint update")
				}
				reply, readErr = args[1].(string), nil
				return redis.NewCmdResult(int64(1), nil)
			case readRows.Hash():
				if keys[1] != q.prefix+"due:test" || args[0] != e.JournaledAt.UnixMilli() || args[1] != 10 {
					t.Fatal("wrong due scan")
				}
				return redis.NewCmdResult(nil, failure)
			default:
				t.Fatal("unexpected script")
				return nil
			}
		},
	}
	if id, err := q.checkpoint(ctx, "test", e.Topic); err != nil || !id.IsZero() {
		t.Fatal("new checkpoint", err)
	}
	if err := q.advance(ctx, "test", e.Topic, e.ID); err != nil {
		t.Fatal(err)
	}
	if id, err := q.checkpoint(ctx, "test", e.Topic); err != nil || id != e.ID {
		t.Fatal("checkpoint round trip", err)
	}
	reply = "malformed"
	if _, err := q.checkpoint(ctx, "test", e.Topic); err == nil {
		t.Fatal("malformed checkpoint accepted")
	}
	readErr = failure
	if _, err := q.checkpoint(ctx, "test", e.Topic); !errors.Is(err, failure) {
		t.Fatal("lost read error", err)
	}
	if _, err := q.ready(ctx, "test", e.JournaledAt, 10); !errors.Is(err, failure) {
		t.Fatal("failed scan reported idle", err)
	}
}

func TestArchiveOrderingAcrossReplayAndClockChanges(t *testing.T) {
	id, eventID := bson.NewObjectID(), bson.NewObjectID()
	row := func(state string, generation, rev, ms int) bson.M {
		return bson.M{"_id": id, "eventID": eventID, "status": state, "replayCount": int32(generation), "queueRevision": int64(rev), "updatedAt": bson.DateTime(ms)}
	}
	for _, test := range []struct {
		name             string
		current, archive bson.M
		reject           bool
	}{
		{"same millisecond rollback", row("pending", 0, 0, 9), row("retry", 0, 2, 9), true},
		{"clock went backwards", row("succeeded", 0, 3, 7), row("processing", 0, 2, 9), false},
		{"archived success", row("processing", 0, 2, 11), row("succeeded", 0, 3, 9), true},
		{"manual replay", row("dead", 0, 6, 12), row("retry", 1, 0, 10), true},
		{"new generation", row("processing", 1, 1, 7), row("dead", 0, 6, 8), false},
	} {
		if obsolete(test.current, test.archive) != test.reject {
			t.Error(test.name)
		}
	}
}

func TestHandoffRotationThroughPartialProgress(t *testing.T) {
	page := []Event{{ID: bson.NewObjectID()}, {ID: bson.NewObjectID()}}
	var pass DispatchResult
	after := nextHandoffPage(bson.NilObjectID, page, 0, 2, &pass)
	if !pass.More || after != page[1].ID {
		t.Fatal("blocked page did not advance")
	}
	pass = DispatchResult{Wake: true}
	page[1].ID = bson.NewObjectID()
	after = nextHandoffPage(after, page, 1, 2, &pass)
	if !pass.More || after != page[1].ID {
		t.Fatal("partial admission rewound cursor")
	}
	pass = DispatchResult{}
	if !nextHandoffPage(after, page[:1], 0, 2, &pass).IsZero() || pass.More {
		t.Fatal("cursor failed to wrap at tail")
	}
	if !nextHandoffPage(after, page, 1, 2, nil).IsZero() {
		t.Fatal("flush retained cursor")
	}
}
