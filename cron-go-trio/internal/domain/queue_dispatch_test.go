package domain

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// watchAcknowledgements fails the test if any event loses its pending flag
// before every consumer that matches it has a durable receipt.
func (r *queueRig) watchAcknowledgements() {
	r.journal.before = func(op string, filter bson.M) error {
		if op != "updateMany" {
			return nil
		}
		for _, id := range array(doc(filter["_id"])["$in"]) {
			for _, e := range r.journal.matching(bson.M{"_id": id}) {
				for _, d := range r.defs {
					if matchDocument(e, normal(d.admission(bson.M{"$in": bson.A{id}}))) && r.receipt(d.ID, id.(bson.ObjectID)) == nil {
						r.t.Errorf("event %v acknowledged without a receipt for %s", e["sourceEventId"], d.ID)
					}
				}
			}
		}
		return nil
	}
}

func (r *queueRig) count(consumer, event string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, h := range r.handled {
		if h == consumer+":"+event {
			n++
		}
	}
	return n
}

// settle runs everything to completion and checks what the owner relies on:
// one receipt per consumer and event, no flags, no leftovers.
func (r *queueRig) settle(s *Store) {
	r.t.Helper()
	for range 40 {
		r.dispatch(s)
		busy := false
		for i := range r.defs {
			busy = r.drain(s, i).Ready > 0 || busy
		}
		if !busy && r.pending() == 0 && len(r.valkey.zset("q:dirty")) == 0 {
			return
		}
		r.advance(time.Second)
	}
	r.t.Fatalf("%d events still pending, %d rows, %d dirty", r.pending(), len(r.valkey.hash("q:rows")), len(r.valkey.zset("q:dirty")))
}

func TestBurstReachesEveryConsumerOnce(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"), goalConsumer("b"), Definition{ID: "never", Topic: "domain", AdminReplay: true, Filter: bson.M{"source": "polar-webhook"}})
	r.watchAcknowledgements()
	last := bson.NilObjectID
	for i := range 2500 {
		last = r.event(time.Duration(i)*time.Millisecond, nil)
	}
	// Nobody handles these, and an unknown schema belongs to nobody yet.
	r.event(0, func(d bson.M) { d["source"] = "unknown" })
	r.event(0, func(d bson.M) { d["schemaVersion"] = 2 })
	s := r.store()
	first := r.pass(s)
	if !first.Wake || !first.More || len(s.dispatch.fanouts) != s.Batch {
		t.Fatal("a burst must start small", first, len(s.dispatch.fanouts))
	}
	r.settle(s)
	if len(r.handled) != 5000 || len(r.receipts.docs) != 5000 {
		t.Fatal(len(r.handled), len(r.receipts.docs))
	}
	if err := s.FlushQueued(t.Context(), r.defs); err != nil {
		t.Fatal(err)
	}
	r.empty("rows", "dirty", "replays", "due:a", "due:b")
	if r.checkpoint("a") != last || r.checkpoint("b") != last || !r.checkpoint("never").IsZero() {
		t.Fatal("checkpoints")
	}
	if len(s.dispatch.fanouts)+len(s.dispatch.settled) != 0 {
		t.Fatal("dispatcher kept state for finished events")
	}
	// A repeated flag is answered from the receipts, in one pass and quietly.
	r.journal.docs[last]["dispatchPending"] = true
	if pass := r.pass(s); pass.Acknowledged != 1 || pass.Wake || r.drain(s, 0).Ready != 0 {
		t.Fatal(pass)
	}
}

// A Valkey restart loses its latest second. The worker doesn't notice.
func TestSurvivingWorkerAfterValkeyRollback(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	r.watchAcknowledgements()
	r.event(0, nil)
	s := r.store()
	r.dispatch(s)
	unclaimed := r.valkey.queueState.clone()
	if res := r.drain(s, 0); res.Succeeded != 1 {
		t.Fatal(res)
	}
	r.dispatch(s) // the success is durable in Mongo
	r.valkey.queueState = unclaimed
	if res := r.drain(s, 0); res.AlreadyComplete != 1 || res.Succeeded != 0 || len(r.handled) != 1 {
		t.Fatal("effect repeated after rollback", res, r.handled)
	}
	r.settle(s)
	r.empty("rows", "due:a")
	if len(r.handled) != 1 {
		t.Fatal(r.handled)
	}
}

func TestSurvivingWorkerAfterValkeyLoss(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	r.watchAcknowledgements()
	r.event(0, nil)
	s := r.store()
	r.settle(s)
	r.event(-10*time.Second, nil) // committed late, with a lower ID
	r.event(2*time.Second, func(d bson.M) { d["dispatchPending"] = false })
	r.advance(20 * time.Second)
	if _, wake := r.dispatch(s); !wake || len(r.valkey.hash("q:rows")) != 2 {
		t.Fatal("late and unflagged events", len(r.valkey.hash("q:rows")))
	}
	r.valkey.queueState = queueState{}.clone()
	r.advance(20 * time.Second)
	if pass := r.pass(s); !pass.Wake || len(r.valkey.hash("q:rows")) != 2 {
		t.Fatal("not recovered in one pass", pass, len(r.valkey.hash("q:rows")))
	}
	if res := r.drain(s, 0); res.Succeeded != 2 {
		t.Fatal(res)
	}
	if err := s.FlushQueued(t.Context(), r.defs); err != nil || r.pending() != 0 || len(r.handled) != 3 {
		t.Fatal(err, r.handled)
	}
	r.checkpoint("a") // both stores agree again
}

func TestOneLostRowDoesNotStrandItsEvent(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"), goalConsumer("b"))
	r.watchAcknowledgements()
	id := r.event(0, nil)
	s := r.store()
	r.dispatch(s)
	// Only the row disappears. Its index entries stay behind.
	delete(r.valkey.hash("q:rows"), deliveryField("a", id))
	if r.drain(s, 0).Ready != 0 || r.drain(s, 1).Succeeded != 1 {
		t.Fatal("orphaned index entry blocked a consumer")
	}
	r.dispatch(s)
	if r.pending() != 1 {
		t.Fatal("acknowledged without the lost delivery")
	}
	r.advance(repairEvery)
	r.settle(s)
	if r.count("a", "1") != 1 || r.count("b", "1") != 1 {
		t.Fatal(r.handled)
	}
}

func TestFullConsumerDelaysOnlyItself(t *testing.T) {
	r := newQueueRig(t, goalConsumer("full"), goalConsumer("free"))
	r.watchAcknowledgements()
	schedule := r.valkey.zset("q:due:full")
	for i := range queueSchedule {
		schedule[fmt.Sprint("filler", i)] = 9e15
	}
	for range 300 {
		r.event(0, nil)
	}
	s := r.store()
	r.dispatch(s)
	if res := r.drain(s, 1); res.Succeeded != 300 {
		t.Fatal("unrelated consumer blocked", res)
	}
	r.dispatch(s)
	if r.pending() != 300 || len(r.receipts.docs) != 300 {
		t.Fatal(r.pending(), len(r.receipts.docs))
	}
	clear(schedule)
	r.settle(s)
	if len(r.handled) != 600 {
		t.Fatal(len(r.handled))
	}
	for i := 1; i < 300; i++ { // still in journal order
		if r.handled[300+i] != fmt.Sprint("full:", i+1) {
			t.Fatal(r.handled[300+i])
		}
	}
}

func TestFullQueueKeepsItsPlace(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"), goalConsumer("b"))
	r.watchAcknowledgements()
	rows := r.valkey.hash("q:rows")
	for i := range queueRows - 50 {
		rows[fmt.Sprint("filler", i)] = "x"
	}
	const events = scanRows + 300
	for range events {
		r.event(0, nil)
	}
	s := r.store()
	r.dispatch(s)
	if len(rows) != queueRows || s.dispatch.resumeAt.IsZero() {
		t.Fatal(len(rows), "rows")
	}
	calls := r.valkey.calls["enqueue"]
	if pass := r.pass(s); pass.More || r.valkey.calls["enqueue"] != calls {
		t.Fatal("busy polling against a full queue", pass)
	}
	// The full queue is nobody's own limit. Once it has room, the very next
	// pass continues where admission stopped.
	for round := 1; round <= 3; round++ {
		for i := range r.defs {
			if res := r.drain(s, i); res.Succeeded != 25 {
				t.Fatal(round, res)
			}
		}
		scans := r.journal.calls["find"]
		pass := r.pass(s)
		if !pass.Wake || pass.Acknowledged != 25 || r.valkey.calls["enqueue"] != calls+round || len(rows) != queueRows {
			t.Fatal("admission didn't resume", round, pass, len(rows))
		}
		if left := len(s.dispatch.todo); left != scanRows-25*(round+1) || r.journal.calls["find"] != scans+1 {
			t.Fatal("lost its place", left, r.journal.calls["find"]-scans)
		}
	}
	for field := range rows {
		if field[:6] == "filler" {
			delete(rows, field)
		}
	}
	r.settle(s)
	if len(r.handled) != 2*events {
		t.Fatal(len(r.handled))
	}
	next := map[string]int{}
	for _, h := range r.handled {
		next[h[:1]]++
		if h != fmt.Sprint(h[:1], ":", next[h[:1]]) {
			t.Fatal("out of order", h)
		}
	}
}

// Results share an archive write, but only while more of them are due.
func TestResultsWaitForCompany(t *testing.T) {
	r := newQueueRig(t, goalConsumer("quick"), goalConsumer("slow"), goalConsumer("slower"))
	r.watchAcknowledgements()
	for range 3 {
		r.event(0, nil)
	}
	s := r.store()
	r.dispatch(s)
	r.drain(s, 0)
	r.advance(10 * time.Millisecond)
	pass := r.pass(s)
	if pass.Worked || pass.More || pass.Again != archivePatience-10*time.Millisecond || len(r.receipts.docs) != 0 {
		t.Fatal("wrote a third at once", pass, len(r.receipts.docs))
	}
	r.advance(pass.Again)
	if pass = r.pass(s); !pass.Worked || pass.Acknowledged != 0 || len(r.receipts.docs) != 3 {
		t.Fatal("results of the quick consumer are stuck", pass, len(r.receipts.docs))
	}
	// Admissions aren't archived until a claim or their delay.
	if pass = r.pass(s); pass.Worked || pass.Again <= 0 || pass.Again > archiveDelay+archivePatience {
		t.Fatal(pass)
	}
	r.drain(s, 1) // half of what is left
	if pass = r.pass(s); !pass.Worked || pass.Acknowledged != 0 || len(r.receipts.docs) != 6 {
		t.Fatal(pass, len(r.receipts.docs))
	}
	r.drain(s, 2)
	if pass = r.pass(s); pass.Acknowledged != 3 || r.pending() != 0 {
		t.Fatal("the last results waited", pass)
	}
	if pass = r.pass(s); pass != (DispatchResult{}) {
		t.Fatal("an idle dispatcher asked for more", pass)
	}
	// One large batch doesn't wait for the rest of the burst.
	for range archiveBatch + 100 {
		r.event(0, nil)
	}
	r.dispatch(s)
	r.drainAll(s, 0)
	if pass = r.pass(s); !pass.Worked || len(r.receipts.docs) != 9+archiveBatch+100 {
		t.Fatal(pass, len(r.receipts.docs))
	}
}

func TestArchiveSurvivesConflictsAndLostReplies(t *testing.T) {
	for _, mode := range []string{"insert reply lost", "insert fails", "receipt already there", "replayed meanwhile", "acknowledgement reply lost", "retire fails"} {
		t.Run(mode, func(t *testing.T) {
			r := newQueueRig(t, goalConsumer("a"), goalConsumer("b"))
			r.watchAcknowledgements()
			guarded := r.journal.before
			var ids []bson.ObjectID
			for range 300 {
				ids = append(ids, r.event(0, nil))
			}
			s := r.store()
			r.dispatch(s)
			failed := false
			once := func(want string) func(string) error {
				return func(op string) error {
					r.mu.Lock()
					defer r.mu.Unlock()
					if op != want || failed {
						return nil
					}
					failed = true
					return errOffline
				}
			}
			wantRuns := 600
			switch mode {
			case "insert reply lost":
				r.receipts.after = once("insert")
			case "insert fails":
				r.receipts.before = func(op string, _ bson.M) error { return once("insert")(op) }
			case "acknowledgement reply lost":
				r.journal.after = once("updateMany")
			case "retire fails":
				r.valkey.before = once("retire")
			case "receipt already there":
				failed = true
				// Another worker archived this one before it lost the lease.
				r.advance(archiveDelay)
				r.dispatch(s)
			case "replayed meanwhile":
				failed = true
				r.advance(archiveDelay)
				r.dispatch(s)
				r.receipts.before = func(op string, _ bson.M) error {
					if op == "bulkWrite" {
						r.receipts.before = nil
						row := r.receipt("a", ids[7])
						row["status"], row["attempts"], row["replayCount"], row["updatedAt"] = "retry", int32(0), int32(1), bson.NewDateTimeFromTime(r.clock.Now().Add(time.Millisecond))
						r.receipts.add(row)
					}
					return nil
				}
				wantRuns++
			}
			for i := range r.defs {
				r.drain(s, i)
			}
			if mode != "receipt already there" && mode != "replayed meanwhile" {
				var err error
				for range 5 {
					if _, e := s.DispatchPass(t.Context(), r.defs); e != nil {
						err = e
					}
				}
				if !errors.Is(err, errOffline) {
					t.Fatal("failure not reported", err)
				}
			}
			r.journal.before = guarded
			r.settle(s)
			r.advance(repairEvery)
			r.settle(s)
			if !failed || len(r.handled) != wantRuns || len(r.receipts.docs) != 600 {
				t.Fatal(failed, len(r.handled), len(r.receipts.docs))
			}
			if mode == "replayed meanwhile" {
				if got := r.receipt("a", ids[7]); got["replayCount"] != int32(1) || got["status"] != "succeeded" || r.count("a", "8") != 2 {
					t.Fatal("replay lost", got)
				}
			}
			r.empty("rows", "dirty", "replays")
		})
	}
}

// A failed chunk must not hold back the receipts that did get through.
func TestPartialArchiveSettlesItsSuccesses(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	r.watchAcknowledgements()
	for range 500 {
		r.event(0, nil)
	}
	s := r.store()
	r.dispatch(s)
	r.drain(s, 0)
	calls := 0
	r.receipts.before = func(op string, _ bson.M) error {
		if op == "insert" {
			r.mu.Lock()
			defer r.mu.Unlock()
			if calls++; calls == 1 {
				return errOffline
			}
		}
		return nil
	}
	if pass, err := s.DispatchPass(t.Context(), r.defs); !errors.Is(err, errOffline) || pass.Acknowledged != 375 || r.pending() != 125 {
		t.Fatal(pass, err, r.pending())
	}
	if acked, _ := r.dispatch(s); acked != 125 || r.pending() != 0 || len(r.handled) != 500 {
		t.Fatal(acked, r.pending())
	}
}

func TestReceiptConflictIsolatesItsEvent(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	id := r.event(0, nil)
	r.receipts.add(bson.M{"consumer": "a", "eventKey": "goals-custom:1:goal.item.added", "eventID": bson.NewObjectID(), "status": "succeeded"})
	r.event(time.Second, nil)
	s := r.store()
	pass, err := s.DispatchPass(t.Context(), r.defs)
	if !errors.Is(err, ErrReceiptConflict) || !pass.Wake {
		t.Fatal(pass, err)
	}
	if res := r.drain(s, 0); res.Succeeded != 1 || !slices.Equal(r.handled, []string{"a:2"}) {
		t.Fatal(res, r.handled)
	}
	for range 3 {
		_, _ = s.DispatchPass(t.Context(), r.defs)
	}
	if left := r.journal.matching(bson.M{"dispatchPending": true}); len(left) != 1 || left[0]["_id"] != id {
		t.Fatal(left)
	}
}

func TestHistoryPassesUnrelatedEvents(t *testing.T) {
	r := newQueueRig(t, goalConsumer("rare"), Definition{ID: "blocked", Topic: "domain", AdminReplay: true, Filter: bson.M{"source": "polar-webhook"}})
	unflagged := func(source string) func(bson.M) {
		return func(d bson.M) { d["source"], d["dispatchPending"] = source, false }
	}
	r.event(-3*time.Hour, unflagged("polar-webhook"))
	for i := range 10001 {
		r.event(-2*time.Hour+time.Duration(i)*time.Millisecond, unflagged("unrelated"))
	}
	goal := r.event(-time.Hour, unflagged("goals-custom"))
	for range 10 {
		r.event(-time.Minute, func(d bson.M) { d["schemaVersion"], d["dispatchPending"] = 2, false })
	}
	// The other consumer can't take its event, so it never gets a receipt.
	for i := range queueSchedule {
		r.valkey.zset("q:due:blocked")[fmt.Sprint("filler", i)] = 9e15
	}
	s := r.store()
	for range 16 {
		r.dispatch(s)
		r.drain(s, 0)
		r.advance(20 * time.Second)
	}
	if r.count("rare", "10003") != 1 || len(r.handled) != 1 || r.checkpoint("rare") != goal || !r.checkpoint("blocked").IsZero() {
		t.Fatal(r.handled, r.checkpoint("rare"), r.checkpoint("blocked"))
	}
	if at := s.dispatch.positions["rare"].scanned; later(at, goal) != at || at == goal {
		t.Fatal("scan stopped at the last match")
	}
}

// History takes shortcuts through events that this process routed. Checkpoints
// must still stop at the first event without a receipt, for each consumer.
func TestHistoryCheckpointsAfterMixedEvents(t *testing.T) {
	polar := Definition{ID: "polar", Topic: "domain", AdminReplay: true, Filter: bson.M{"source": "polar-webhook"}}
	pattern := Definition{ID: "pattern", Topic: "domain", AdminReplay: true, Filter: bson.M{"sourceEventId": bson.M{"$regex": "7$"}}}
	r := newQueueRig(t, goalConsumer("a"), goalConsumer("b"), polar, pattern)
	expect := func() {
		t.Helper()
		for _, d := range r.defs {
			var want bson.ObjectID
			events := r.journal.matching(d.admission(bson.M{"$gt": bson.NilObjectID}))
			slices.SortFunc(events, func(a, b bson.M) int { return compareValues(a["_id"], b["_id"]) })
			for _, e := range events {
				if got := r.receipt(d.ID, e["_id"].(bson.ObjectID)); got == nil || got["eventID"] != e["_id"] {
					break
				}
				want = e["_id"].(bson.ObjectID)
			}
			if got := r.checkpoint(d.ID); got != want {
				t.Errorf("%s: checkpoint %v, want %v", d.ID, got, want)
			}
		}
	}
	s := r.store()
	r.event(-time.Hour, nil)
	r.settle(s)
	for i := range historyIDs + 600 {
		r.event(time.Duration(i)*time.Second/10, func(d bson.M) {
			switch {
			case i%50 == 0:
				d["source"] = "polar-webhook"
			case i%3 == 0:
				d["source"] = "unrelated"
			}
			if i == 300 || i == historyIDs+200 {
				d["source"], d["dispatchPending"] = "goals-custom", false
			}
		})
	}
	r.settle(s)
	if len(s.dispatch.verified) < historyIDs {
		t.Fatal("nothing to skip", len(s.dispatch.verified))
	}
	r.advance(historyEvery)
	r.dispatch(s)
	expect()
	r.settle(s)
	r.advance(historyEvery)
	r.dispatch(s)
	expect()
	if kept := len(s.dispatch.verified); kept > 200 {
		t.Error("remembers events that every checkpoint has passed:", kept)
	}

	// A conflict blocks its own consumer only.
	r.sequence++
	r.receipts.add(bson.M{"consumer": "b", "eventKey": fmt.Sprintf("goals-custom:%d:goal.item.added", r.sequence+20), "eventID": bson.NewObjectID(), "status": "succeeded"})
	for i := range 100 {
		r.event(20*time.Minute+time.Duration(i)*time.Second, nil)
	}
	for range 5 {
		if _, err := s.DispatchPass(t.Context(), r.defs); err != nil && !errors.Is(err, ErrReceiptConflict) {
			t.Fatal(err)
		}
		for i := range r.defs {
			r.drainAll(s, i)
		}
		r.advance(historyEvery)
	}
	expect()
	if r.checkpoint("a") == r.checkpoint("b") {
		t.Error("the conflict had no effect")
	}
	expect()

	// The final flush only needs event IDs for what this process handled.
	r = newQueueRig(t, goalConsumer("a"), goalConsumer("b"), polar)
	s = r.store()
	for i := range 3000 {
		r.event(time.Duration(i)*time.Millisecond, nil)
	}
	r.settle(s)
	var matched atomic.Int64
	r.journal.before = func(op string, filter bson.M) error {
		if op == "find" && has(filter, "topic") {
			matched.Add(int64(len(r.journal.matching(filter))))
		}
		return nil
	}
	if err := s.FlushQueued(t.Context(), r.defs); err != nil {
		t.Fatal(err)
	}
	expect()
	if n := matched.Load(); n > 0 {
		t.Error("read", n, "known events again")
	}
}

func TestInvalidReceiptIsolatesItself(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	s := r.store()
	ids := []bson.ObjectID{r.event(0, nil), r.event(time.Second, nil)}
	r.settle(s)
	broken := r.receipt("a", ids[0])
	delete(broken, "topic")
	broken["status"] = "retry"
	r.receipts.add(broken)
	lost := r.receipt("a", ids[1])
	lost["status"], lost["replayCount"], lost["nextAttemptAt"] = "retry", 1, r.clock.Now()
	r.receipts.add(lost)
	r.event(time.Minute, nil)
	r.advance(repairEvery)
	pass, err := s.DispatchPass(t.Context(), r.defs)
	if !errors.Is(err, ErrReceiptInvalid) || !pass.Wake {
		t.Fatal(pass, err)
	}
	if res := r.drain(s, 0); res.Succeeded != 2 || r.count("a", "2") != 2 || r.count("a", "3") != 1 {
		t.Fatal(res, r.handled)
	}
	r.dispatch(s) // reported once per sweep
	if r.pending() != 0 {
		t.Fatal("another event is stuck")
	}
}

func TestHistoryBacklogWithoutFlags(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	var last bson.ObjectID
	for i := range 2300 {
		last = r.event(time.Duration(i-3000)*time.Second, func(d bson.M) { delete(d, "dispatchPending") })
	}
	s := r.store()
	for range 10 {
		r.dispatch(s)
		r.drain(s, 0)
		r.advance(time.Second)
	}
	if len(r.handled) != 2300 {
		t.Fatal("legacy backlog moves too slowly", len(r.handled))
	}
	r.advance(historyEvery)
	r.dispatch(s)
	if r.checkpoint("a") != last {
		t.Fatal("checkpoint", r.checkpoint("a"))
	}
}

func TestUnsupportedFilterAsksMongo(t *testing.T) {
	r := newQueueRig(t, Definition{ID: "pattern", Topic: "domain", AdminReplay: true, Filter: bson.M{"source": bson.M{"$regex": "^goals"}}},
		Definition{ID: "inside", Topic: "domain", AdminReplay: true, Filter: bson.M{"payload.tags.name": "x"}})
	r.watchAcknowledgements()
	for i := range 250 {
		r.event(0, func(d bson.M) {
			d["dispatchPending"] = i%2 == 0
			d["payload"] = bson.M{"itemKey": "test", "quantity": 1, "tags": bson.A{bson.M{"name": "y"}, bson.M{"name": "x"}}}
		})
	}
	r.event(0, func(d bson.M) { d["source"] = "other" })
	s := r.store()
	r.settle(s)
	r.advance(historyEvery)
	r.settle(s)
	perConsumer := map[string]int{}
	for _, d := range r.receipts.docs {
		perConsumer[str(d["consumer"])]++
	}
	if perConsumer["pattern"] != 250 || perConsumer["inside"] != 250 || r.pending() != 0 {
		t.Fatal(perConsumer, r.pending())
	}
}

func TestRotationReachesLateLowerID(t *testing.T) {
	r := newQueueRig(t, goalConsumer("slow"), goalConsumer("quick"))
	for i := range 2*scanRows + 100 {
		r.event(time.Duration(i)*time.Millisecond, nil)
	}
	s := r.store()
	r.dispatch(s) // "slow" never drains, so all of them stay on their way
	if len(s.dispatch.fanouts) != 2*scanRows+100 {
		t.Fatal(len(s.dispatch.fanouts))
	}
	r.event(-time.Hour, nil)
	r.event(time.Hour, nil)
	reads := r.journal.calls["find"]
	pass := r.pass(s)
	if !pass.Wake || pass.More || pass.Again <= 0 || pass.Again > rotateEvery || r.journal.calls["find"] != reads+2 {
		t.Fatal("a new event must not need a full scan", pass, r.journal.calls["find"]-reads)
	}
	r.advance(rotateEvery)
	r.dispatch(s) // one more look, and then none until something happens
	if pass = r.pass(s); pass.Wake || pass.More || pass.Again > 0 && pass.Again < archivePatience {
		t.Fatal(pass)
	}
	r.drainAll(s, 1)
	if r.count("quick", fmt.Sprint(2*scanRows+101)) != 1 || r.count("quick", fmt.Sprint(2*scanRows+102)) != 1 {
		t.Fatal("late or new event stuck behind waiting ones")
	}
}

func (r *queueRig) drainAll(s *Store, consumer int) {
	for r.drain(s, consumer).Ready > 0 {
	}
}

func TestAdminReplayReplacesAnOldAttempt(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	id := r.event(0, nil)
	s := r.store()
	r.settle(s)
	old := r.receipt("a", id)
	old["status"], old["nextAttemptAt"] = "retry", r.clock.Now().Add(time.Hour)
	raw, _ := bson.Marshal(old)
	r.put("a", id, string(raw), r.clock.Now().Add(time.Hour), 0) // AOF rollback
	replayed := r.receipt("a", id)
	replayed["status"], replayed["attempts"], replayed["replayCount"], replayed["nextAttemptAt"] = "retry", 0, 1, r.clock.Now()
	r.receipts.add(replayed)
	r.advance(repairEvery)
	if _, wake := r.dispatch(s); !wake {
		t.Fatal("replay not found")
	}
	r.settle(s)
	if got := r.receipt("a", id); len(r.handled) != 2 || got["status"] != "succeeded" || got["replayCount"] != int32(1) || got["attempts"] != int32(1) {
		t.Fatal(r.handled, got)
	}
	r.empty("rows", "replays", "due:a")
}

// Rows and dirty scores from the version before this one, and back again.
func TestRolloutKeepsQueuedRows(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	r.watchAcknowledgements()
	now := r.clock.Now()
	pending, running, done := r.event(0, nil), r.event(time.Second, nil), r.event(2*time.Second, nil)
	r.put("a", pending, oldRow(r, "a", pending, nil), now, 1)
	r.put("a", running, oldRow(r, "a", running, bson.M{"status": "processing", "leaseToken": "old", "attempts": 1, "lockedUntil": now.Add(30 * time.Second), "queueRevision": int64(1)}), now.Add(30*time.Second), 2)
	r.put("a", done, oldRow(r, "a", done, bson.M{"status": "succeeded", "attempts": 1, "completedAt": now, "queueRevision": int64(2)}), now, float64(now.UnixMilli())+1e9)
	delete(r.valkey.zset("q:due:a"), deliveryField("a", done))
	s := r.store()
	r.dispatch(s)
	if len(r.receipts.docs) != 3 || r.receipt("a", running)["legacyCounter"] != int64(1<<60+1) || r.receipt("a", done)["status"] != "succeeded" {
		t.Fatal("old rows not archived", r.receipts.docs)
	}
	if res := r.drain(s, 0); res.Succeeded != 1 || r.count("a", "1") != 1 {
		t.Fatal("live lease of the old process ignored", res, r.handled)
	}
	r.advance(30 * time.Second)
	r.settle(s)
	if len(r.handled) != 2 || r.receipt("a", running)["attempts"] != int32(2) || r.pending() != 0 {
		t.Fatal(r.handled, r.receipt("a", running))
	}

	// Going back: the previous version reads any BSON row with its fields and
	// takes the highest dirty score plus one as its next sequence number.
	r.event(time.Minute, nil)
	r.dispatch(s)
	for field, raw := range r.valkey.hash("q:rows") {
		var typed delivery
		var row bson.M
		if bson.Unmarshal([]byte(raw), &typed) != nil || bson.Unmarshal([]byte(raw), &row) != nil || typed.Status != "pending" || row["updatedAt"] != bson.NewDateTimeFromTime(r.clock.Now()) {
			t.Fatal(row)
		}
		r.valkey.zset("q:dirty")[field]++
	}
	r.advance(archiveDelay + time.Millisecond)
	r.settle(s)
	if len(r.handled) != 3 {
		t.Fatal(r.handled)
	}
}

func TestFlushLeavesARecoverableArchive(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	r.watchAcknowledgements()
	waits, done := r.event(0, nil), r.event(time.Second, nil)
	r.handler = func(_ string, e Event) error {
		if e.ID == waits {
			return Missing("owner:pending")
		}
		return nil
	}
	s := r.store()
	r.pass(s) // --once: one pass, the consumers, then the final flush
	r.drain(s, 0)
	if err := s.FlushQueued(t.Context(), r.defs); err != nil {
		t.Fatal(err)
	}
	if r.pending() != 0 || r.receipt("a", waits)["status"] != "retry" || r.receipt("a", done)["status"] != "succeeded" || r.checkpoint("a") != done {
		t.Fatal(r.receipts.docs)
	}
	r.empty("dirty")
	// The retry survives the loss of the queue.
	r.valkey.queueState = queueState{}.clone()
	r.handler = nil
	r.advance(time.Minute)
	r.settle(r.store())
	if r.receipt("a", waits)["status"] != "succeeded" || r.receipt("a", waits)["attempts"] != int32(1) {
		t.Fatal(r.receipt("a", waits))
	}
}

func TestFlushAcknowledgesAnOldBacklog(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	r.watchAcknowledgements()
	// An earlier process stopped between its receipts and the flags.
	const events = 2*handoffMax + 300
	for i := range events {
		id := r.event(time.Duration(i)*time.Millisecond, nil)
		row := newDelivery("a", &Event{ID: id, EventKey: str(r.journal.docs[id]["eventKey"]), Topic: "domain"}, r.clock.Now())
		if i == 1500 {
			continue // this one still needs its delivery
		}
		r.receipts.add(bson.Raw(appendReceipt(nil, row.raw)))
	}
	if err := r.store().FlushQueued(t.Context(), r.defs); err != nil {
		t.Fatal(err)
	}
	if r.pending() != 1 || len(r.receipts.docs) != events-1 || len(r.valkey.hash("q:rows")) != 0 {
		t.Fatal(r.pending(), len(r.receipts.docs))
	}
}

// A consumer that can't move on must not exhaust the memory that saves the
// others from reading their events again.
func TestStuckConsumerDoesNotSlowTheOthers(t *testing.T) {
	stuck := Definition{ID: "stuck", Topic: "domain", AdminReplay: true, Filter: bson.M{"source": "polar-webhook"}}
	r := newQueueRig(t, goalConsumer("a"), stuck)
	r.event(0, func(d bson.M) { d["source"] = "polar-webhook" })
	r.receipts.add(bson.M{"consumer": "stuck", "eventKey": "goals-custom:1:goal.item.added", "eventID": bson.NewObjectID(), "status": "succeeded"})
	s := r.store()
	round := func(events int) {
		t.Helper()
		for i := range events {
			r.event(time.Second+time.Duration(i)*time.Millisecond, nil)
		}
		for range 20 {
			if _, err := s.DispatchPass(t.Context(), r.defs); err != nil && !Isolated(err) {
				t.Fatal(err)
			}
			r.drainAll(s, 0)
		}
		r.advance(historyEvery + historyMargin)
	}
	for range verifiedEvents {
		s.dispatch.verify(bson.NewObjectIDFromTimestamp(r.clock.Now().Add(time.Second)), []string{"a"})
	}
	round(100)
	round(100)
	if n := len(s.dispatch.verified); n > verifiedEvents/2 {
		t.Fatal("still full:", n)
	}
	round(2000)
	reads := 0
	r.journal.before = func(op string, filter bson.M) error {
		if op == "find" && filter["source"] == "goals-custom" {
			reads += len(r.journal.matching(filter))
		}
		return nil
	}
	last := r.event(time.Second, nil)
	round(0)
	round(0)
	if r.checkpoint("a") != last || !r.checkpoint("stuck").IsZero() || reads > 1 {
		t.Fatal("read", reads, "known events again; checkpoint", r.checkpoint("a"), last)
	}
}

func TestIdleDispatcherWaits(t *testing.T) {
	r := newQueueRig(t, goalConsumer("a"))
	s := r.store()
	r.dispatch(s)
	r.event(0, nil)
	r.dispatch(s)
	writes := r.valkey.calls["enqueue"]
	for range 20 { // the consumer is busy, and the dispatcher has nothing to do
		if pass := r.pass(s); pass.More || pass.Wake || pass.Acknowledged != 0 {
			t.Fatal(pass)
		}
	}
	if r.valkey.calls["enqueue"] != writes {
		t.Fatal("admitted again")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.DispatchPass(ctx, r.defs); err == nil {
		t.Fatal("cancelled pass succeeded")
	}
}
