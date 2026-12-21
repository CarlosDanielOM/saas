package domain

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// oldRow is a row as versions before this one stored it: any field order,
// with fields that this version doesn't know.
func oldRow(r *queueRig, consumer string, id bson.ObjectID, change bson.M) string {
	e := r.journal.matching(bson.M{"_id": id})[0]
	row := bson.M{"_id": bson.NewObjectID(), "consumer": consumer, "topic": e["topic"], "eventID": id, "eventKey": e["eventKey"],
		"status": "pending", "attempts": 0, "nextAttemptAt": nil, "lockedUntil": nil, "leaseToken": nil, "firstAttemptAt": nil,
		"replayCount": 0, "expiresAt": e["expiresAt"], "createdAt": r.clock.Now(), "updatedAt": r.clock.Now(), "legacyCounter": int64(1<<60 + 1)}
	for k, v := range change {
		row[k] = v
	}
	raw, err := bson.Marshal(row)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(raw)
}

func (r *queueRig) put(consumer string, id bson.ObjectID, raw string, due time.Time, dirty float64) {
	field := deliveryField(consumer, id)
	r.valkey.hash("q:rows")[field] = raw
	r.valkey.zset("q:due:" + consumer)[field] = float64(due.UnixMilli())
	if dirty > 0 {
		r.valkey.zset("q:dirty")[field] = dirty
	}
}

func (r *queueRig) empty(keys ...string) {
	r.t.Helper()
	for _, key := range keys {
		if n := len(r.valkey.hash("q:"+key)) + len(r.valkey.zset("q:"+key)); n != 0 {
			r.t.Fatalf("%d entries left in %s", n, key)
		}
	}
}

func TestQueueBinaryLeaseSequence(t *testing.T) {
	r := newQueueRig(t, goalConsumer("test"))
	id := r.event(0, nil)
	e, _, err := r.store().events(t.Context(), []bson.ObjectID{id})
	if err != nil {
		t.Fatal(err)
	}
	r.put("test", id, oldRow(r, "test", id, nil), r.clock.Now(), 0)
	s := r.store()
	items, err := s.queue.ready(t.Context(), "test", r.clock.Now(), 10, nil)
	if err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	item := items[0]
	ctx := withQueueItem(t.Context(), item)
	if _, err = queuedDelivery(ctx, "other", *e[id]); err == nil {
		t.Fatal("wrong consumer")
	}
	d, err := queuedDelivery(ctx, "test", *e[id])
	if err != nil {
		t.Fatal(err)
	}
	field := item.field
	stored := func() string { return r.valkey.hash("q:rows")[field] }
	due := func() int64 { return int64(r.valkey.zset("q:due:test")[field]) }

	// A row that changed since it was read can't be claimed.
	before := stored()
	r.valkey.hash("q:rows")[field] = oldRow(r, "test", id, bson.M{"attempts": 1})
	if _, err = s.claim(ctx, d, r.clock.Now()); !errors.Is(err, mongo.ErrNoDocuments) || item.d.Attempts != 0 || string(item.raw) != before {
		t.Fatal("stale claim changed the snapshot", err)
	}
	r.valkey.hash("q:rows")[field] = before

	start := r.clock.Now()
	claim, err := s.claim(ctx, d, start)
	if err != nil || claim.Token == nil || claim.Attempts != 1 || !claim.FirstAttempt.Equal(start) || due() != start.Add(s.Lease).UnixMilli() || stored() != string(item.raw) {
		t.Fatal("claim", claim, err)
	}
	r.advance(20 * time.Second)
	until, err := s.renew(ctx, d.ID, Lease{Token: *claim.Token}, r.clock.Now())
	if err != nil || due() != until.UnixMilli() || item.d.Attempts != 1 {
		t.Fatal("renewal", err)
	}
	set, refund := outcome(*e[id], Missing("owner:pending"), 1, 5, r.clock.Now(), 12)
	r.valkey.before = func(string) error { return errOffline }
	live := guard{id: d.ID, now: r.clock.Now(), token: *claim.Token}
	if ok, err := s.update(ctx, live, set, refund); ok || !errors.Is(err, errOffline) || item.d.Status != "processing" {
		t.Fatal("failed write advanced local state", err)
	}
	r.valkey.before = nil
	if ok, err := s.update(ctx, guard{id: d.ID, now: r.clock.Now(), token: "other"}, set, refund); ok || err != nil {
		t.Fatal("wrong token accepted", err)
	}
	if ok, err := s.update(ctx, live, set, refund); !ok || err != nil || item.d.Attempts != 0 || item.d.Status != "retry" || item.d.Token != nil {
		t.Fatal("refund", err)
	}
	item.prior = nil
	if _, err = s.claim(ctx, item.d, r.clock.Now()); !errors.Is(err, mongo.ErrNoDocuments) {
		t.Fatal("early retry", err)
	}
	r.clock.set(item.d.NextAttempt)
	retry, err := s.claim(ctx, item.d, r.clock.Now())
	if err != nil || *retry.Token == *claim.Token || !retry.FirstAttempt.Equal(start) {
		t.Fatal("retry", err)
	}
	stop, cancel := context.WithCancel(ctx)
	cancel()
	live = guard{id: d.ID, now: r.clock.Now(), token: *retry.Token}
	done := baseResult("succeeded", r.clock.Now(), 1)
	if ok, err := s.update(stop, live, done, false); ok || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled context wrote a result", err)
	}
	r.clock.set(retry.LockedUntil)
	if ok, err := s.update(ctx, live, done, false); ok || err != nil {
		t.Fatal("expired lease completed", err)
	}
	r.clock.set(retry.LockedUntil.Add(-time.Second))
	if ok, err := s.update(ctx, live, done, false); !ok || err != nil {
		t.Fatal("completion", err)
	}
	saved, err := decodeDocument([]byte(stored()))
	if err != nil || saved["status"] != "succeeded" || saved["legacyCounter"] != int64(1<<60+1) || saved["_id"] != d.ID || saved["eventID"] != id || saved["attempts"] != int32(1) {
		t.Fatal("terminal receipt lost BSON fields", saved, err)
	}
	if len(r.valkey.zset("q:due:test")) != 0 {
		t.Fatal("finished delivery still scheduled")
	}
}

// The server checks a deadline when it applies a write, not when it was sent.
func TestQueueDeadlineAtTheServer(t *testing.T) {
	r := newQueueRig(t, goalConsumer("test"))
	r.event(0, nil)
	s := r.store()
	r.dispatch(s)
	r.valkey.before = func(script string) error {
		if script == "write" {
			r.advance(2 * time.Minute) // stuck in a socket past the lease
			r.valkey.before = nil
		}
		return nil
	}
	if res := r.drain(s, 0); res.Deferred != 1 || len(r.handled) != 0 {
		t.Fatal("expired claim ran", res, r.handled)
	}
}

func TestGuardAgreesWithItsFilter(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	id := bson.NewObjectID()
	mine, other := "mine", "other"
	guards := []guard{{id: id, now: now}, {id: bson.NewObjectID(), now: now}, {id: id, now: now, token: mine}, {id: id, now: now.Add(-time.Minute), token: mine},
		{id: id, now: now, below: 5}, {id: id, now: now, spent: 5}, {id: id, now: now, exact: &delivery{Status: "pending"}},
		{id: id, now: now, exact: &delivery{Status: "processing", Token: &mine}}, {id: id, now: now, exact: &delivery{Status: "processing", Token: &other}}}
	checked := 0
	for _, status := range []string{"pending", "processing", "retry", "succeeded", "dead", "skipped"} {
		for _, token := range []*string{nil, &mine} {
			for _, locked := range []time.Duration{0, -time.Second, time.Second} {
				for _, next := range []time.Duration{0, -time.Second, time.Second} {
					for _, attempts := range []int{0, 5} {
						d := delivery{ID: id, Status: status, Token: token, Attempts: attempts}
						row := bson.M{"_id": id, "status": status, "attempts": attempts, "leaseToken": token, "lockedUntil": nil, "nextAttemptAt": nil}
						if locked != 0 {
							d.LockedUntil = now.Add(locked)
							row["lockedUntil"] = d.LockedUntil
						}
						if next != 0 {
							d.NextAttempt = now.Add(next)
							row["nextAttemptAt"] = d.NextAttempt
						}
						for i, g := range guards {
							if want := matchDocument(normal(row), normal(g.filter())); g.allows(d, g.now) != want {
								t.Fatalf("guard %d on %v: Mongo says %t", i, row, want)
							}
							checked++
						}
					}
				}
			}
		}
	}
	if checked < 1000 {
		t.Fatal("matrix too small")
	}
}

func TestArchiveOrderingAcrossReplayAndClockChanges(t *testing.T) {
	id, eventID := bson.NewObjectID(), bson.NewObjectID()
	row := func(state string, generation, rev, ms int) *storedReceipt {
		raw, _ := bson.Marshal(bson.M{"_id": id, "eventID": eventID, "status": state, "replayCount": int32(generation), "queueRevision": int64(rev), "updatedAt": bson.DateTime(ms)})
		r, err := decodeRecord(raw)
		if err != nil || r.bad != "" {
			t.Fatal(err, r.bad)
		}
		return &storedReceipt{record: r, raw: raw}
	}
	for _, test := range []struct {
		name             string
		current, archive *storedReceipt
		reject           bool
	}{
		{"no receipt", row("pending", 0, 0, 9), nil, false},
		{"same millisecond rollback", row("pending", 0, 0, 9), row("retry", 0, 2, 9), true},
		{"clock went backwards", row("succeeded", 0, 3, 7), row("processing", 0, 2, 9), false},
		{"archived success", row("processing", 0, 2, 11), row("succeeded", 0, 3, 9), true},
		{"manual replay", row("dead", 0, 6, 12), row("retry", 1, 0, 10), true},
		{"new generation", row("processing", 1, 1, 7), row("dead", 0, 6, 8), false},
	} {
		if obsolete(&test.current.record, test.archive) != test.reject {
			t.Error(test.name)
		}
	}
}

func TestDrainClaimsAheadInOrder(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	var want []string
	for i := range 250 {
		r.event(time.Duration(i)*time.Second, nil)
		want = append(want, fmt.Sprint("a:", i+1))
	}
	s := r.store()
	r.dispatch(s)
	rt := &observer{}
	res, err := s.Drain(t.Context(), r.defs[0], rt)
	if err != nil || res.Succeeded != 250 || res.Ready != 250 || !slices.Equal(r.handled, want) {
		t.Fatal(res, err, len(r.handled))
	}
	// One write per delivery, plus the first claim of a page that wasn't
	// loaded yet when the page before it ended.
	if n := r.valkey.calls["write"]; n < 251 || n > 253 {
		t.Fatal("claims didn't travel with completions:", n)
	}
	for i, kind := range rt.reports {
		if kind != []string{"beforeClaim", "claimed", "finished"}[i%3] {
			t.Fatal("lifecycle out of order at", i, kind)
		}
	}
	if acked, _ := r.dispatch(s); acked != 250 || r.pending() != 0 {
		t.Fatal("acknowledged", acked)
	}
	for _, d := range r.receipts.docs {
		if d["status"] != "succeeded" || d["attempts"] != int32(1) {
			t.Fatal(d)
		}
	}
	r.empty("rows", "dirty", "due:a")
}

func TestStopReturnsUnstartedClaims(t *testing.T) {
	for _, mode := range []string{"claimed ahead", "claimed alone", "retry claimed ahead"} {
		t.Run(mode, func(t *testing.T) {
			r := newQueueRig(t, goalConsumer("a"))
			first := r.event(0, nil)
			second := r.event(time.Second, nil)
			s := r.store()
			r.dispatch(s)
			if mode == "retry claimed ahead" {
				r.put("a", second, oldRow(r, "a", second, bson.M{"status": "retry", "attempts": 2, "nextAttemptAt": r.clock.Now()}), r.clock.Now(), 1)
			}
			field := deliveryField("a", second)
			before, _ := decodeRecord([]byte(r.valkey.hash("q:rows")[field]))
			due := r.valkey.zset("q:due:a")[field]
			stop, signal := context.WithCancel(t.Context())
			defer signal()
			r.handler = func(_ string, e Event) error {
				if e.ID == first {
					signal()
				}
				return nil
			}
			if mode != "claimed alone" {
				// Stop between the write that claims the second and its turn.
				r.handler = nil
				r.valkey.after = func(script string) error {
					if script == "write" && r.valkey.calls["write"] == 2 {
						signal()
					}
					return nil
				}
			}
			res, err := s.Drain(stop, r.defs[0], &observer{})
			if err != nil || res.Succeeded != 1 || len(r.handled) != 1 {
				t.Fatal(res, err, r.handled)
			}
			after, err := decodeRecord([]byte(r.valkey.hash("q:rows")[field]))
			if err != nil || after.d.Status != before.d.Status || after.d.Attempts != before.d.Attempts || after.d.Token != nil || !after.d.LockedUntil.IsZero() ||
				!after.d.NextAttempt.Equal(before.d.NextAttempt) || after.updated != before.updated || r.valkey.zset("q:due:a")[field] != due {
				t.Fatalf("claim not undone: %+v %v", after, err)
			}
			if mode != "claimed alone" && after.revision != before.revision+2 {
				t.Fatal("an archived claim could outrank the restored row", after.revision)
			}
			// The next process doesn't wait for a lease.
			r.valkey.after, r.handler = nil, nil
			if res = r.drain(r.store(), 0); res.Succeeded != 1 || len(r.handled) != 2 {
				t.Fatal("restart", res, r.handled)
			}
		})
	}
}

func TestLostWriteReplyNeverRepeatsAnEffect(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	r.event(0, nil)
	r.event(time.Second, nil)
	s := r.store()
	r.dispatch(s)
	r.valkey.after = func(script string) error {
		if script == "write" && r.valkey.calls["write"] == 2 {
			return errors.New("reply lost")
		}
		return nil
	}
	rt := &observer{}
	if _, err := s.Drain(t.Context(), r.defs[0], rt); err == nil || rt.lost == nil {
		t.Fatal("ambiguous completion must end the process", err)
	}
	r.valkey.after = nil
	next := r.store()
	if res := r.drain(next, 0); res.Ready != 0 {
		t.Fatal("live lease ignored", res)
	}
	r.advance(time.Minute)
	if res := r.drain(next, 0); res.Succeeded != 1 || !slices.Equal(r.handled, []string{"a:1", "a:2"}) {
		t.Fatal(res, r.handled)
	}
}

func TestDrainBoundsJournalMemory(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	large := string(make([]byte, drainBytes/2))
	for range 5 {
		r.event(0, func(d bson.M) { d["padding"] = large })
	}
	gone := r.event(time.Second, nil)
	s := r.store()
	r.dispatch(s)
	delete(r.journal.docs, gone)
	if res := r.drain(s, 0); res.Succeeded != 5 || res.Dead != 1 || r.journal.calls["findOne"] == 0 {
		t.Fatal(res, r.journal.calls)
	}
	r.dispatch(s)
	if got := r.receipts.matching(bson.M{"eventID": gone, "status": "dead", "lastErrorCode": "journal_missing"}); len(got) != 1 {
		t.Fatal(r.receipts.docs)
	}
}

func TestQueueFailuresStayVisible(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	id := r.event(0, nil)
	s := r.store()
	r.valkey.before = func(script string) error { return errOffline }
	if pass, err := s.DispatchPass(t.Context(), r.defs); !errors.Is(err, errOffline) || pass.Wake || r.pending() != 1 {
		t.Fatal("offline queue accepted an event", pass, err)
	}
	if _, err := s.Drain(t.Context(), r.defs[0], &observer{}); !errors.Is(err, errOffline) {
		t.Fatal("failed scan reported idle", err)
	}
	r.valkey.before = nil
	r.valkey.hash("q:checkpoints")["a:domain"] = "malformed"
	if _, err := r.store().DispatchPass(t.Context(), r.defs); err == nil {
		t.Fatal("malformed checkpoint accepted")
	}
	delete(r.valkey.hashes, "q:checkpoints")
	r.valkey.hash("q:rows")[deliveryField("a", id)] = "not BSON"
	if _, err := s.Drain(t.Context(), r.defs[0], &observer{}); err == nil {
		t.Fatal("corrupt row ignored")
	}
}

func TestFinalRetrySurvivesLostPreviousReply(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	r.event(0, nil)
	id := r.event(time.Second, nil)
	s := r.store()
	r.dispatch(s)
	r.put("a", id, oldRow(r, "a", id, bson.M{"status": "retry", "attempts": s.MaxAttempts - 1, "nextAttemptAt": r.clock.Now()}), r.clock.Now(), 1)
	r.valkey.after = func(script string) error {
		if script == "write" && r.valkey.calls["write"] == 2 {
			return errors.New("reply lost")
		}
		return nil
	}
	if _, err := s.Drain(t.Context(), r.defs[0], &observer{}); err == nil {
		t.Fatal("expected lost reply")
	}
	r.valkey.after = nil
	if res := r.drain(r.store(), 0); res.Succeeded != 1 || !slices.Equal(r.handled, []string{"a:1", "a:2"}) {
		t.Fatal(res, r.handled)
	}
}

func TestRawInsertWriteErrors(t *testing.T) {
	s := &Store{}
	e := followEvent()
	now := time.Now()
	items := []*queueItem{newDelivery("a", &e, now), newDelivery("b", &e, now), newDelivery("c", &e, now)}
	s.command = func(context.Context, bson.Raw) error {
		return mongo.WriteException{WriteConcernError: &mongo.WriteConcernError{Code: 64}}
	}
	if done, held, err := s.insertChunk(t.Context(), items); err == nil || len(done)+len(held) != 0 {
		t.Fatal("unconfirmed archive", done, held, err)
	}
	s.command = func(context.Context, bson.Raw) error {
		return mongo.WriteException{WriteErrors: mongo.WriteErrors{{Index: 0, Code: 11000}, {Index: 2, Code: 121}}}
	}
	if done, held, err := s.insertChunk(t.Context(), items); err == nil || !slices.Equal(done, items[1:2]) || !slices.Equal(held, items[:1]) {
		t.Fatal("partial archive", done, held, err)
	}
}
