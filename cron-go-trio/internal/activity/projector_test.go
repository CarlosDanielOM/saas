package activity

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	wt "dimacron/internal/workertest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var (
	planAt      = time.UnixMilli(1800000000000).UTC()
	planSession = bson.NewObjectIDFromTimestamp(planAt)
)

func planRow(id string, at time.Duration, kind, actor string, offset float64) activityRow {
	t := planAt.Add(at)
	return activityRow{ID: id, ChannelID: "7", SessionID: planSession, OccurredAt: t, Offset: offset, Kind: kind, Actor: actor,
		ExpiresAt: t.Add(activityRetention)}
}

func findChange(t *testing.T, p *plan, scope, kind, key, actor string, bucket float64) *change {
	t.Helper()
	id := Hash("7", planSession.Hex(), scope, kind, key, actor, bucket)
	for _, c := range p.changes {
		if c.id == id {
			return c
		}
	}
	t.Fatalf("no %s/%s/%s/%s/%v aggregate", scope, kind, key, actor, bucket)
	return nil
}

func incKeys(c *change) []string {
	var keys []string
	for _, e := range c.inc.doc() {
		keys = append(keys, e.Key)
	}
	return keys
}

func TestPlanBatchReducesLikeTheSource(t *testing.T) {
	m1 := planRow("m1", 0, "message", "a", 10)
	m1.ActorLabel, m1.Emotes = "Ann", []Emote{{Key: "k", Label: "Kappa", Count: 2}}
	m2 := planRow("m2", time.Second, "message", "a", 20)
	m2.ActorLabel, m2.Emotes = "Ann2", []Emote{{Key: "k", Label: "Kappa2", Count: 1}}
	bot := planRow("m3", 2*time.Second, "message", BotAccountID, 30)
	anonymous := planRow("m4", 3*time.Second, "message", "", 400)
	command := planRow("c1", 4*time.Second, "command", "b", 50)
	command.Key, command.Outcome = "!hi", "error"
	follow := planRow("f1", 5*time.Second, "follow", "", 60)
	bits := planRow("b1", 6*time.Second, "bits", "", 70)
	hundred, raiders := 100.0, 25.0
	bits.Value = &hundred
	raid := planRow("r1", 7*time.Second, "raid", "", 80)
	raid.Value = &raiders
	p := planBatch([]activityRow{m1, m2, bot, anonymous, command, follow, bits, raid})

	summary := findChange(t, p, "summary", "", "", "", -1)
	if want := []string{"messages", "emotes", "emoteMessages", "commands", "follows", "bits", "raids"}; !slices.Equal(incKeys(summary), want) {
		t.Fatalf("summary $inc order %v", incKeys(summary))
	}
	for i, want := range map[int]float64{cMessages: 4, cEmotes: 3, cEmoteMessages: 2, cCommands: 1, cFollows: 1, cBits: 100, cRaids: 1} {
		if summary.inc.val[i] != want {
			t.Errorf("summary %s = %v, want %v", aggregateCounters[i], summary.inc.val[i], want)
		}
	}
	if summary.inc.has(cFailures) || summary.inc.has(cChatters) {
		t.Error("failures and chatters belong to command ranks, actors and charts only")
	}
	rank := findChange(t, p, "rank", "emote", "k", "", -1)
	if rank.label != "Kappa" || rank.inc.val[cCount] != 3 || rank.inc.val[cMessages] != 2 {
		t.Errorf("emote rank %+v", rank)
	}
	if actor := findChange(t, p, "actor", "emote", "k", "a", -1); actor.label != "Ann" {
		t.Errorf("first actor label wins, got %q", actor.label)
	}
	if c := findChange(t, p, "rank", "command", "!hi", "", -1); c.label != "!hi" || c.inc.val[cFailures] != 1 || c.inc.val[cCount] != 1 {
		t.Errorf("command rank %+v", c)
	}
	if c := findChange(t, p, "actor", "command", "!hi", "b", -1); c.label != "b" || c.inc.val[cFailures] != 1 {
		t.Errorf("command actor %+v", c)
	}
	first, second := findChange(t, p, "chart", "", "", "", 0), findChange(t, p, "chart", "", "", "", 1)
	if first.inc.val[cMessages] != 3 || second.inc.val[cMessages] != 1 || !second.inc.has(cEmoteMessages) || second.inc.val[cEmoteMessages] != 0 {
		t.Errorf("charts %+v %+v", first.inc, second.inc)
	}
	if !first.hasMessage || !first.messageAt.Equal(m1.OccurredAt) || !first.firstAt.Equal(m1.OccurredAt) || !first.expiresAt.Equal(raid.ExpiresAt) {
		t.Errorf("chart bounds %+v", first)
	}
	// Bot and anonymous messages have no receipt; one chatter, one bucket, last expiry.
	if len(p.receipts) != 1 {
		t.Fatalf("receipts %d", len(p.receipts))
	}
	r := p.receipts[0]
	if r.id != Hash("7", planSession.Hex(), "distinct", "a", 0.0) || r.chart != first || !r.expiresAt.Equal(m2.ExpiresAt) || r.bucket != 0 {
		t.Errorf("receipt %+v", r)
	}
	// An added zero is still touched: $setOnInsert leaves it out, as the source does.
	for _, e := range second.update(1, planAt, 0)[0].Value.(bson.D) {
		if e.Key == "emoteMessages" {
			t.Error("touched zero counter written by $setOnInsert")
		}
	}
}

func TestReplayOrderKeepsLabelsAndExpiry(t *testing.T) {
	// IDs sort opposite to event time, as a persisted batch may load them.
	early := planRow("z", 0, "message", "a", 10)
	early.Emotes = []Emote{{Key: "k", Label: "First", Count: 1}}
	late := planRow("a", time.Second, "message", "a", 11)
	late.Emotes = []Emote{{Key: "k", Label: "Second", Count: 1}}
	rows := []activityRow{late, early}
	sortRows(rows)
	if rows[0].ID != "z" {
		t.Fatalf("replay order %s, %s", rows[0].ID, rows[1].ID)
	}
	p := planBatch(rows)
	if rank := findChange(t, p, "rank", "emote", "k", "", -1); rank.label != "First" {
		t.Errorf("replayed label %q", rank.label)
	}
	if len(p.receipts) != 1 || !p.receipts[0].expiresAt.Equal(late.ExpiresAt) {
		t.Errorf("replayed receipt expiry %+v", p.receipts)
	}
	tie := []activityRow{planRow("b", 0, "follow", "", 0), planRow("a", 0, "follow", "", 0)}
	if sortRows(tie); tie[0].ID != "a" {
		t.Error("same-time rows must sort by id")
	}
}

// upserted applies an update to a missing document: every operator then
// just sets its fields. A path in two operators would be a server error.
func upserted(t *testing.T, id string, update bson.D) map[string]any {
	t.Helper()
	out := map[string]any{"_id": id}
	for _, op := range update {
		for _, e := range op.Value.(bson.D) {
			if _, dup := out[e.Key]; dup {
				t.Fatalf("conflicting update path %s", e.Key)
			}
			out[e.Key] = e.Value
		}
	}
	return out
}

func checkStored(t *testing.T, name string, doc bson.D, want map[string]any) {
	t.Helper()
	keys := make([]string, len(doc))
	got := make(map[string]any, len(doc))
	for i, e := range doc {
		keys[i] = e.Key
		got[e.Key] = e.Value
	}
	if len(keys) == 0 || keys[0] != "_id" || !slices.IsSorted(keys[1:]) || len(got) != len(doc) {
		t.Errorf("%s field order %v", name, keys)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s insert %v, upsert would store %v", name, got, want)
	}
}

func TestInsertDocumentsMatchTheSourceUpserts(t *testing.T) {
	m := planRow("m", 0, "message", "a", 10)
	m.Emotes = []Emote{{Key: "k", Label: "Kappa", Count: 2.5}}
	c := planRow("c", time.Second, "command", "b", 700)
	c.Key = "!hi"
	p := planBatch([]activityRow{m, c})
	at := planAt.Add(time.Minute)
	for _, ch := range p.changes {
		for _, chatters := range []float64{0, 2} {
			checkStored(t, fmt.Sprintf("%s/%s chatters=%v", ch.key.scope, ch.key.kind, chatters),
				ch.document(7, at, chatters), upserted(t, ch.id, ch.update(7, at, chatters)))
		}
	}
	r := p.receipts[0]
	source := bson.D{
		{Key: "channelID", Value: "7"}, {Key: "session_id", Value: planSession}, {Key: "scope", Value: "distinct"},
		{Key: "kind", Value: "message"}, {Key: "actor", Value: "a"}, {Key: "key", Value: ""}, {Key: "bucket", Value: Num(0)},
		{Key: "firstSeq", Value: Num(7)}, {Key: "expiresAt", Value: m.ExpiresAt}}
	for _, n := range aggregateCounters {
		source = append(source, bson.E{Key: n, Value: int32(0)})
	}
	source = append(source, bson.E{Key: "lastSeq", Value: int32(0)})
	checkStored(t, "receipt", r.document(7), upserted(t, r.id, bson.D{{Key: "$setOnInsert", Value: source}}))
}

func TestReceiptCacheKeepsStoredExpiryWithMargin(t *testing.T) {
	var c receiptCache
	now := planAt
	c.put("a", now.Add(3*time.Minute))
	c.put("b", now.Add(time.Minute))
	if at, ok := c.known("a", now); !ok || !at.Equal(now.Add(3*time.Minute)) {
		t.Fatalf("known a = %v, %v", at, ok)
	}
	if _, ok := c.known("b", now); ok {
		t.Error("a receipt the TTL monitor may delete soon counted as known")
	}
	if _, ok := c.known("missing", now); ok {
		t.Error("unknown receipt")
	}
	for i := range receiptCacheSize {
		c.put(fmt.Sprint(i), now.Add(time.Hour))
	}
	if _, ok := c.known("a", now); !ok {
		t.Error("previous generation dropped too early")
	}
	for i := range receiptCacheSize {
		c.put(fmt.Sprint("x", i), now.Add(time.Hour))
	}
	if _, ok := c.known("a", now); ok {
		t.Error("cache grew past two generations")
	}
	c.clear()
	if _, ok := c.known(fmt.Sprint("x", receiptCacheSize-1), now); ok {
		t.Error("clear kept entries")
	}
}

func TestBulkErrorClassification(t *testing.T) {
	dup := func(errs map[int]mongo.WriteError) mongo.ClientBulkWriteException {
		return mongo.ClientBulkWriteException{WriteErrors: errs}
	}
	if i, ok := duplicateAt(fmt.Errorf("wrapped: %w", dup(map[int]mongo.WriteError{3: {Index: 3, Code: 11000}}))); !ok || i != 3 {
		t.Errorf("duplicate at %d, %v", i, ok)
	}
	for name, err := range map[string]error{
		"nil":        nil,
		"plain":      errors.New("network"),
		"validation": dup(map[int]mongo.WriteError{3: {Index: 3, Code: 121}}),
		"two":        dup(map[int]mongo.WriteError{1: {Code: 11000}, 2: {Code: 11000}}),
		"top level":  mongo.ClientBulkWriteException{WriteError: &mongo.WriteError{Code: 11000}, WriteErrors: map[int]mongo.WriteError{1: {Code: 11000}}},
		"concern":    mongo.ClientBulkWriteException{WriteConcernErrors: []mongo.WriteConcernError{{Code: 64}}, WriteErrors: map[int]mongo.WriteError{1: {Code: 11000}}},
	} {
		if _, ok := duplicateAt(err); ok {
			t.Errorf("%s classified as a duplicate", name)
		}
	}
	bulk := func(codes ...int) mongo.BulkWriteException {
		var out mongo.BulkWriteException
		for i, code := range codes {
			out.WriteErrors = append(out.WriteErrors, mongo.BulkWriteError{WriteError: mongo.WriteError{Index: 4 + 5*i, Code: code}})
		}
		return out
	}
	if idx, err := duplicates(bulk(11000, 11000)); err != nil || !slices.Equal(idx, []int{4, 9}) {
		t.Errorf("duplicates = %v, %v", idx, err)
	}
	if idx, err := duplicates(nil); err != nil || idx != nil {
		t.Error("success reported duplicates")
	}
	concern := bulk(11000)
	concern.WriteConcernError = &mongo.WriteConcernError{Code: 64}
	for name, err := range map[string]error{"mixed": bulk(11000, 121), "concern": concern, "plain": errors.New("network"), "empty": bulk()} {
		if _, got := duplicates(err); got == nil {
			t.Errorf("%s accepted as duplicates only", name)
		}
	}
	res := &mongo.ClientBulkWriteResult{UpdateResults: map[int]mongo.ClientBulkWriteUpdateResult{2: {MatchedCount: 1}, 3: {}}}
	if !matched(res, 2) || matched(res, 3) || matched(res, 0) || matched(nil, 0) {
		t.Error("matched")
	}
}

func bulkFailure(index, code int) wt.Step {
	results := bson.A{}
	for i := range index {
		results = append(results, bson.M{"ok": 1, "idx": int32(i), "n": int32(1), "nModified": int32(1)})
	}
	results = append(results, bson.M{"ok": 0, "idx": int32(index), "code": int32(code), "errmsg": "rejected"})
	return wt.Reply("bulkWrite", "", bson.D{{Key: "ok", Value: 1}, {Key: "nErrors", Value: 1}, {Key: "nInserted", Value: 0},
		{Key: "nMatched", Value: index}, {Key: "nModified", Value: index}, {Key: "nUpserted", Value: 0}, {Key: "nDeleted", Value: 0},
		{Key: "cursor", Value: bson.M{"id": int64(0), "ns": "admin.$cmd.bulkWrite", "firstBatch": results}}})
}

func chatRow(r *wt.Rig, id string) bson.M {
	return bson.M{"_id": id, "channelID": "7", "session_id": planSession, "kind": "message", "actor": "a", "offset": 12,
		"occurredAt": r.Now(), "expiresAt": r.Now().Add(activityRetention)}
}

func missing(doc bson.Raw, path ...string) bool {
	_, err := doc.LookupErr(path...)
	return err != nil
}

func TestWarmProjectorHotPath(t *testing.T) {
	r := wt.New(t)
	cmds := r.Script(t,
		// Cold: initialize, claim, nothing pending, release.
		wt.Update(CollState), wt.Claim(CollState, bson.M{"_id": ProjectorStateID, "seq": 5}), wt.Find(CollActivity), wt.Update(CollState),
		// A new chatter: one read, one ordered write (claim, receipt, chart, summary, barrier, ack, clear).
		wt.Find(CollActivity, chatRow(r, "m1")), wt.ClientBulk(7),
		// The same chatter again: the receipt is known.
		wt.Find(CollActivity, chatRow(r, "m2")), wt.ClientBulk(6),
		// Idle: one read and no write; after the recheck interval one checkpoint read.
		wt.Find(CollActivity), wt.Find(CollActivity), wt.Find(CollState, bson.M{"_id": ProjectorStateID}))
	p, start := NewStreamProjector(r.Env, 500), r.Now()
	for i, events := range []int{0, 1, 1, 0, 0} {
		if i == 4 {
			_ = r.Clock.Sleep(r.Ctx, stateRecheck)
		}
		out, err := p.Pass(r.Ctx)
		if err != nil || out.Events != events || out.Ready {
			t.Fatalf("pass %d = %+v, %v", i, out, err)
		}
	}
	first := cmds[5]
	if !first.Lookup("ordered").Boolean() || !first.Lookup("errorsOnly").Boolean() ||
		first.Lookup("ops", "0", "filter", "seq").AsInt64() != 5 || !first.Lookup("ops", "0", "upsert").Boolean() ||
		first.Lookup("ops", "0", "filter", "leaseUntil", "$lte").DateTime() != start.UnixMilli() ||
		first.Lookup("ops", "0", "updateMods", "$set", "active", "seq").AsInt64() != 6 {
		t.Fatalf("claim %v", first)
	}
	if first.Lookup("ops", "1", "document", "firstSeq").AsInt64() != 6 || first.Lookup("ops", "1", "document", "actor").StringValue() != "a" ||
		first.Lookup("ops", "2", "updateMods", "$inc", "chatters").AsInt64() != 1 || first.Lookup("ops", "2", "updateMods", "$set", "lastSeq").AsInt64() != 6 ||
		!missing(first, "ops", "3", "updateMods", "$inc", "chatters") {
		t.Fatalf("projection writes %v", first)
	}
	if !first.Lookup("ops", "4", "upsert").Boolean() || first.Lookup("ops", "4", "filter", "active.seq").AsInt64() != 6 ||
		first.Lookup("ops", "5", "filter", "_id").StringValue() != "m1" || !first.Lookup("ops", "5", "updateMods", "$set", "processed").Boolean() ||
		missing(first, "ops", "6", "updateMods", "$unset", "active") {
		t.Fatalf("fence and acknowledgement %v", first)
	}
	second := cmds[7]
	if !missing(second, "ops", "1", "insert") || !missing(second, "ops", "1", "updateMods", "$inc", "chatters") ||
		second.Lookup("ops", "1", "updateMods", "$setOnInsert", "chatters").AsInt64() != 0 || second.Lookup("ops", "0", "filter", "seq").AsInt64() != 6 {
		t.Fatalf("returning chatter %v", second)
	}
}

func TestWarmProjectorConflictsAndDuplicates(t *testing.T) {
	r := wt.New(t)
	receipt := Hash("7", planSession.Hex(), "distinct", "a", 0.0)
	cmds := r.Script(t,
		wt.Update(CollState), wt.Claim(CollState, bson.M{"_id": ProjectorStateID, "seq": 5}), wt.Find(CollActivity), wt.Update(CollState),
		// Another projector moved the checkpoint: nothing was written, go cold at once.
		wt.Find(CollActivity, chatRow(r, "m1")), bulkFailure(0, 11000),
		wt.Update(CollState), wt.Claim(CollState, bson.M{"_id": ProjectorStateID, "seq": 9}), wt.Find(CollActivity), wt.Update(CollState),
		// The chatter already had a receipt from an earlier sequence: the bulk stops before any chart.
		wt.Find(CollActivity, chatRow(r, "m2")), bulkFailure(1, 11000),
		wt.Find(CollState, bson.M{"_id": ProjectorStateID}),
		wt.Find(CollAggregates, bson.M{"_id": receipt, "firstSeq": 3, "expiresAt": r.Now().Add(time.Hour)}),
		wt.Insert(CollAggregates), wt.ClientBulk(3),
		// Now known: no insert.
		wt.Find(CollActivity, chatRow(r, "m3")), wt.ClientBulk(6),
		// A failed acknowledgement keeps the batch for a replay and releases the lease.
		wt.Find(CollActivity, chatRow(r, "m4")), bulkFailure(4, 121), wt.Update(CollState))
	p := NewStreamProjector(r.Env, 500)
	for i, want := range []struct {
		events int
		ready  bool
	}{{0, false}, {0, true}, {0, false}, {1, false}, {1, false}} {
		out, err := p.Pass(r.Ctx)
		if err != nil || out.Events != want.events || out.Ready != want.ready {
			t.Fatalf("pass %d = %+v, %v", i, out, err)
		}
	}
	if chart := cmds[14]; chart.Lookup("documents", "0", "chatters").AsInt64() != 0 || chart.Lookup("documents", "0", "messages").AsInt64() != 1 ||
		chart.Lookup("documents", "0", "lastSeq").AsInt64() != 10 {
		t.Fatalf("an earlier receipt must not count again: %v", chart)
	}
	if !missing(cmds[17], "ops", "1", "insert") {
		t.Fatalf("known receipt inserted again: %v", cmds[17])
	}
	if _, err := p.Pass(r.Ctx); err == nil || p.warm {
		t.Fatalf("failed acknowledgement = %v, warm %v", err, p.warm)
	}
	if release := cmds[20]; release.Lookup("updates", "0", "q", "owner").StringValue() == "" ||
		release.Lookup("updates", "0", "u", "$set", "leaseUntil").DateTime() != 0 {
		t.Fatalf("owner-scoped release %v", release)
	}
}

func TestCompleteWarmWrite(t *testing.T) {
	// 4 updates, one receipt insert, and one ACK covering 5 source rows.
	res := &mongo.ClientBulkWriteResult{Acknowledged: true, MatchedCount: 8, UpsertedCount: 1, InsertedCount: 1}
	if !completeWarmWrite(res, 6, 5) {
		t.Fatal("full bulk not recognized")
	}
	res.MatchedCount--
	if completeWarmWrite(res, 6, 5) {
		t.Fatal("zero-match clear accepted")
	}
	res.MatchedCount++
	res.Acknowledged = false
	if completeWarmWrite(res, 6, 5) {
		t.Fatal("unacknowledged write accepted")
	}
}
