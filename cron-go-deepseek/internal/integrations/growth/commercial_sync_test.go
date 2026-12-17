package growth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
)

type commercialTestClock struct{ now time.Time }

func (c *commercialTestClock) Now() time.Time { return c.now }

func commercialTestID(seconds, n int64) string {
	return fmt.Sprintf("%08x%016x", seconds, n)
}

func commercialTestProject(row commercialRow, cutoff time.Time) commercialProjection {
	switch typed := row.Data.(type) {
	case commercialUsageReceiptRow:
		return commercialProjectUsageReceipt(typed, cutoff)
	case commercialPolarJournalRow:
		return commercialProjectPolarRow(typed, cutoff)
	default:
		return commercialProjection{Skip: commercialSkipInvalid}
	}
}

type commercialTestSource struct {
	name string
	rows []commercialRow
	read int
}

func (s *commercialTestSource) source() commercialSource {
	inRange := func(after, before string) []commercialRow {
		out := make([]commercialRow, 0)
		for _, row := range s.rows {
			if row.ID > after && row.ID < before {
				out = append(out, row)
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		return out
	}
	return commercialSource{
		Name: s.name,
		Read: func(ctx context.Context, after, before string, limit int) ([]commercialRow, error) {
			s.read++
			rows := inRange(after, before)
			if len(rows) > limit {
				rows = rows[:limit]
			}
			return rows, nil
		},
		IDs: func(ctx context.Context, after, before string, limit int) ([]string, error) {
			rows := inRange(after, before)
			if len(rows) > limit {
				rows = rows[:limit]
			}
			ids := make([]string, len(rows))
			for i, row := range rows {
				ids[i] = row.ID
			}
			return ids, nil
		},
		ByIDs: func(ctx context.Context, ids []string) ([]commercialRow, error) {
			wanted := map[string]bool{}
			for _, id := range ids {
				wanted[id] = true
			}
			out := make([]commercialRow, 0)
			for _, row := range s.rows {
				if wanted[row.ID] {
					out = append(out, row)
				}
			}
			return out, nil
		},
		Count: func(ctx context.Context, after, before string, cap int) (int64, error) {
			n := int64(len(inRange(after, before)))
			if n > int64(cap) {
				n = int64(cap)
			}
			return n, nil
		},
		Project: commercialTestProject,
	}
}

type commercialTestDoc struct {
	cursor   string
	trail    string
	cutoffAt time.Time
	totals   map[string]int64
	status   *commercialDeliveryStatus
}

type commercialTestScan struct {
	source  string
	at      time.Time
	through time.Time
}

type commercialTestStore struct {
	docs    map[string]*commercialTestDoc
	races   int
	scanErr error
	scans   []commercialTestScan
}

func newCommercialTestStore() *commercialTestStore {
	return &commercialTestStore{docs: map[string]*commercialTestDoc{}}
}

func (s *commercialTestStore) Open(ctx context.Context, source string, cutoff commercialCutoff) (commercialLaneState, error) {
	doc, ok := s.docs[source]
	if !ok {
		doc = &commercialTestDoc{cursor: cutoff.ID, trail: cutoff.ID, cutoffAt: cutoff.At, totals: map[string]int64{}}
		s.docs[source] = doc
	}
	return commercialLaneState{Cursor: doc.cursor, Trail: doc.trail, CutoffAt: doc.cutoffAt}, nil
}

func (s *commercialTestStore) Advance(ctx context.Context, source, lane, from, to string, totals map[string]int64) (bool, error) {
	doc := s.docs[source]
	if doc == nil {
		return false, nil
	}
	if s.races > 0 {
		s.races--
		return false, nil
	}
	if lane == commercialLaneCursor {
		if doc.cursor != from {
			return false, nil
		}
		doc.cursor = to
	} else {
		if doc.trail != from {
			return false, nil
		}
		doc.trail = to
	}
	for k, v := range totals {
		doc.totals[k] += v
	}
	return true, nil
}

func (s *commercialTestStore) Note(ctx context.Context, source string, totals map[string]int64, status *commercialDeliveryStatus) error {
	doc := s.docs[source]
	if doc == nil {
		return nil
	}
	for k, v := range totals {
		doc.totals[k] += v
	}
	if status != nil {
		copied := *status
		doc.status = &copied
	}
	return nil
}

func (s *commercialTestStore) Scanned(ctx context.Context, source string, at, through time.Time) error {
	if s.scanErr != nil {
		return s.scanErr
	}
	s.scans = append(s.scans, commercialTestScan{source: source, at: at, through: through})
	return nil
}

type commercialTestDirectory struct {
	owners map[string]*commercialOwner
	vetoed map[string]bool
}

func (d *commercialTestDirectory) Resolve(ctx context.Context, keys []commercialOwnerKey) (map[string]*commercialOwner, error) {
	out := map[string]*commercialOwner{}
	for _, key := range keys {
		lookup := key.CustomerID
		if key.Kind == "channel" {
			lookup = key.ChannelID
		}
		out[commercialOwnerKeyID(key)] = d.owners[lookup]
	}
	return out, nil
}

func (d *commercialTestDirectory) Vetoed(ctx context.Context, refs []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, ref := range refs {
		if d.vetoed[ref] {
			out[ref] = true
		}
	}
	return out, nil
}

type commercialTestEngine struct {
	stored map[string]string
	calls  [][]string
	script []commercialDeliveryOutcome
	poison func(map[string]any) bool
}

func newCommercialTestEngine() *commercialTestEngine {
	return &commercialTestEngine{stored: map[string]string{}}
}

func (e *commercialTestEngine) deliver(ctx context.Context, bodies []string) (commercialDeliveryOutcome, error) {
	decoded := make([]map[string]any, 0, len(bodies))
	raw := make([]string, 0, len(bodies))
	for _, body := range bodies {
		var event map[string]any
		if err := json.Unmarshal([]byte(body), &event); err != nil {
			return commercialDeliveryOutcome{Kind: commercialOutcomeRetry, Code: commercialOutcomeInternal}, nil
		}
		decoded = append(decoded, event)
		raw = append(raw, body)
	}
	e.calls = append(e.calls, raw)
	if len(e.script) > 0 {
		outcome := e.script[0]
		e.script = e.script[1:]
		return outcome, nil
	}
	for i, event := range decoded {
		eventID, _ := event["event_id"].(string)
		if e.poison != nil && e.poison(event) {
			return commercialDeliveryOutcome{Kind: commercialOutcomeRejected, Status: 409}, nil
		}
		if stored, ok := e.stored[eventID]; ok && stored != raw[i] {
			return commercialDeliveryOutcome{Kind: commercialOutcomeRejected, Status: 409}, nil
		}
	}
	accepted, deduplicated := 0, 0
	for i, event := range decoded {
		eventID, _ := event["event_id"].(string)
		if _, ok := e.stored[eventID]; ok {
			deduplicated++
		} else {
			e.stored[eventID] = raw[i]
			accepted++
		}
	}
	return commercialDeliveryOutcome{Kind: commercialOutcomeOK, Accepted: accepted, Deduplicated: deduplicated}, nil
}

type commercialTestHarness struct {
	t         *testing.T
	clock     *commercialTestClock
	usage     *commercialTestSource
	polar     *commercialTestSource
	store     *commercialTestStore
	engine    *commercialTestEngine
	directory *commercialTestDirectory
	ids       *commercialIDs
	warnings  *[]string
	startedAt time.Time
}

func newCommercialTestHarness(t *testing.T, owners map[string]*commercialOwner, vetoed []*commercialOwner) *commercialTestHarness {
	t.Helper()
	ids, err := commercialNewIDs(strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}
	clock := &commercialTestClock{now: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)}
	vetoMap := map[string]bool{}
	for _, owner := range vetoed {
		if owner == nil {
			continue
		}
		ref, err := ids.creatorRef(owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		vetoMap[ref] = true
	}
	if owners == nil {
		owners = map[string]*commercialOwner{}
	}
	warnings := []string{}
	return &commercialTestHarness{
		t:         t,
		clock:     clock,
		usage:     &commercialTestSource{name: commercialSourceUsage},
		polar:     &commercialTestSource{name: commercialSourcePolar},
		store:     newCommercialTestStore(),
		engine:    newCommercialTestEngine(),
		directory: &commercialTestDirectory{owners: owners, vetoed: vetoMap},
		ids:       ids,
		warnings:  &warnings,
		startedAt: clock.now,
	}
}

func (h *commercialTestHarness) makeSync(readLimit int64) *commercialSync {
	opts := commercialSyncOptions{
		StartedAt: h.startedAt,
		Now:       h.clock.Now,
		Warn: func(message string, fields map[string]any) {
			*h.warnings = append(*h.warnings, message)
		},
	}
	if readLimit > 0 {
		value := readLimit
		opts.ReadLimit = &value
	}
	return newCommercialSync(commercialSyncDeps{
		Sources:   []commercialSource{h.polar.source(), h.usage.source()},
		Directory: h.directory,
		Store:     h.store,
		Deliver:   h.engine.deliver,
		IDs:       h.ids,
	}, opts)
}

func commercialTestUsageRow(id string, occurredAt time.Time, over func(*commercialUsageReceiptRow)) commercialRow {
	row := commercialUsageReceiptRow{
		ID: id, ChannelID: "533538623", CustomerID: commercialTestCustomer, EntryID: "aiu_" + id,
		OccurredAt: occurredAt, EntryKind: "usage", Category: "tts", Operation: "synthesize",
		Source: "tts_queue", AdjustmentType: "", Provider: "fish", Model: "",
		Credits: 100, CostUSD: 0.002,
	}
	if over != nil {
		over(&row)
	}
	return commercialRow{ID: id, Data: row}
}

func (h *commercialTestHarness) hasWarning(message string) bool {
	for _, warning := range *h.warnings {
		if warning == message {
			return true
		}
	}
	return false
}

func TestCommercialSyncFirstRunCutoffAndStableCursor(t *testing.T) {
	T0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	S0 := T0.Unix()
	h := newCommercialTestHarness(t, map[string]*commercialOwner{
		"533538623": {ID: commercialTestOwner, Plan: "premium"},
	}, nil)
	h.usage.rows = append(h.usage.rows,
		commercialTestUsageRow(commercialTestID(S0-30, 1), T0.Add(-30*time.Second), nil),
		commercialTestUsageRow(commercialTestID(S0+5, 1), T0.Add(-24*time.Hour), nil),
		commercialTestUsageRow(commercialTestID(S0+5, 2), T0.Add(5*time.Second), nil),
	)
	syncState := h.makeSync(0)
	if report, err := syncState.pass(context.Background()); err != nil || report.Sent != 0 || len(h.engine.calls) != 0 {
		t.Fatalf("before settlement lag: %+v %v calls=%d", report, err, len(h.engine.calls))
	}
	h.clock.now = T0.Add(70 * time.Second)
	report, err := syncState.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Sent != 1 || len(h.engine.calls) != 1 {
		t.Fatalf("report %+v calls %d", report, len(h.engine.calls))
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(h.engine.calls[0][0]), &event); err != nil {
		t.Fatal(err)
	}
	if event["type"] != "usage" || event["feature"] != "tts" || event["credits"].(float64) != 100 ||
		event["cost_nanos"].(float64) != 2000000 || event["plan"] != "premium" {
		t.Fatalf("unexpected event: %v", event)
	}
	doc := h.store.docs[commercialSourceUsage]
	if doc.cursor != commercialTestID(S0+5, 2) || !doc.cutoffAt.Equal(T0) {
		t.Fatalf("state cursor=%s cutoff=%v", doc.cursor, doc.cutoffAt)
	}
	if doc.totals["skip_pre_cutoff"] != 1 || doc.totals["accepted"] != 1 {
		t.Fatalf("totals: %v", doc.totals)
	}
	// A later process keeps the first cutoff and does not resend.
	h.clock.now = T0.Add(1000 * time.Second)
	h.startedAt = T0.Add(900 * time.Second)
	later := h.makeSync(0)
	if _, err := later.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.engine.calls) != 1 || !h.store.docs[commercialSourceUsage].cutoffAt.Equal(T0) {
		t.Fatal("later process must keep first cutoff and resend nothing")
	}
}

func TestCommercialSyncAckFailureHaltAndClean(t *testing.T) {
	T0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	S0 := T0.Unix()
	owner := &commercialOwner{ID: commercialTestOwner, Plan: "premium"}
	h := newCommercialTestHarness(t, map[string]*commercialOwner{"533538623": owner}, nil)
	h.usage.rows = append(h.usage.rows,
		commercialTestUsageRow(commercialTestID(S0+1, 1), T0.Add(time.Second), nil),
		commercialTestUsageRow(commercialTestID(S0+2, 1), T0.Add(2*time.Second), nil),
	)
	h.clock.now = T0.Add(70 * time.Second)
	syncState := h.makeSync(0)
	cutoff := h.store.docs[commercialSourceUsage]
	if cutoff != nil {
		t.Fatal("state must open lazily")
	}
	h.engine.script = append(h.engine.script, commercialDeliveryOutcome{Kind: commercialOutcomeRetry, Code: "http_503"})
	report, err := syncState.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	doc := h.store.docs[commercialSourceUsage]
	if !report.Failed || report.Error != "http_503" || doc.cursor != commercialCutoffFor(T0).ID ||
		doc.status == nil || doc.status.Failures != 1 || doc.status.LastError == nil || *doc.status.LastError != "http_503" ||
		syncState.consecutiveFailures() != 1 {
		t.Fatalf("retry state: report=%+v status=%+v", report, doc.status)
	}
	h.engine.script = append(h.engine.script, commercialDeliveryOutcome{Kind: commercialOutcomeHalt, Code: "unauthorized"})
	report, err = syncState.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !report.Halted || !report.Failed || doc.cursor != commercialCutoffFor(T0).ID || doc.status == nil || !doc.status.Halted {
		t.Fatalf("halt state: %+v %+v", report, doc.status)
	}
	report, err = syncState.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Failed || report.Sent != 2 || doc.cursor != commercialTestID(S0+2, 1) ||
		doc.status == nil || doc.status.Failures != 0 || doc.status.LastError != nil || doc.status.Halted ||
		syncState.consecutiveFailures() != 0 {
		t.Fatalf("clean state: report=%+v status=%+v", report, doc.status)
	}
}

func TestCommercialSyncRejectedEventIsolated(t *testing.T) {
	T0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	S0 := T0.Unix()
	owner := &commercialOwner{ID: commercialTestOwner, Plan: "premium"}
	h := newCommercialTestHarness(t, map[string]*commercialOwner{"533538623": owner}, nil)
	for n := int64(1); n <= 7; n++ {
		h.usage.rows = append(h.usage.rows, commercialTestUsageRow(commercialTestID(S0+1, n), T0.Add(time.Second), func(row *commercialUsageReceiptRow) {
			if n == 4 {
				row.Credits = 13
			}
		}))
	}
	h.engine.poison = func(event map[string]any) bool { return event["credits"].(float64) == 13 }
	h.clock.now = T0.Add(70 * time.Second)
	report, err := h.makeSync(0).pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Sent != 6 || report.Rejected != 1 || report.Failed || report.Requests > 7 {
		t.Fatalf("report: %+v", report)
	}
	doc := h.store.docs[commercialSourceUsage]
	if doc.cursor != commercialTestID(S0+1, 7) || doc.totals["rejected"] != 1 {
		t.Fatalf("state: %+v", doc)
	}
	if !h.hasWarning("growth commercial event refused") {
		t.Fatal("missing refusal warning")
	}
}

func TestCommercialSyncSkipsUnownedAndVetoedWithoutBlocking(t *testing.T) {
	T0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	S0 := T0.Unix()
	user2 := &commercialOwner{ID: "64b7f0c2a1b2c3d4e5f60799", Plan: "pro"}
	user3 := &commercialOwner{ID: "64b7f0c2a1b2c3d4e5f60798", Plan: "free"}
	h := newCommercialTestHarness(t, map[string]*commercialOwner{
		"111": nil, "222": user2, "333": user3,
	}, []*commercialOwner{user2})
	h.usage.rows = append(h.usage.rows,
		commercialTestUsageRow(commercialTestID(S0+1, 1), T0.Add(time.Second), func(row *commercialUsageReceiptRow) { row.ChannelID = "111" }),
		commercialTestUsageRow(commercialTestID(S0+1, 2), T0.Add(time.Second), func(row *commercialUsageReceiptRow) { row.ChannelID = "222" }),
		commercialTestUsageRow(commercialTestID(S0+1, 3), T0.Add(time.Second), func(row *commercialUsageReceiptRow) { row.ChannelID = "333" }),
	)
	h.clock.now = T0.Add(70 * time.Second)
	report, err := h.makeSync(0).pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Sent != 1 || report.Skipped != 2 || len(h.engine.calls) != 1 || len(h.engine.calls[0]) != 1 {
		t.Fatalf("report: %+v calls=%d", report, len(h.engine.calls))
	}
	doc := h.store.docs[commercialSourceUsage]
	if doc.cursor != commercialTestID(S0+1, 3) || doc.totals["skip_unowned"] != 1 || doc.totals["skip_vetoed"] != 1 {
		t.Fatalf("state: %+v", doc)
	}
}

func TestCommercialSyncTrailingLateCommitAndRestartDedupe(t *testing.T) {
	T0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	S0 := T0.Unix()
	owner := &commercialOwner{ID: commercialTestOwner, Plan: "premium"}
	h := newCommercialTestHarness(t, map[string]*commercialOwner{"533538623": owner}, nil)
	for _, n := range []int64{1, 2, 3} {
		seconds := int64(10 * n)
		h.usage.rows = append(h.usage.rows, commercialTestUsageRow(commercialTestID(S0+seconds, 1), T0.Add(time.Duration(seconds)*time.Second), nil))
	}
	h.clock.now = T0.Add(100 * time.Second)
	syncState := h.makeSync(0)
	if _, err := syncState.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.engine.stored) != 3 {
		t.Fatalf("stored=%d", len(h.engine.stored))
	}
	// A late commit behind the cursor is never seen by the main lane.
	h.usage.rows = append(h.usage.rows, commercialTestUsageRow(commercialTestID(S0+15, 9), T0.Add(15*time.Second), nil))
	h.clock.now = T0.Add(110 * time.Second)
	if _, err := syncState.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.engine.stored) != 3 {
		t.Fatalf("late row should not be seen by main lane yet: stored=%d", len(h.engine.stored))
	}
	// A restart forgets resolved rows: the overlap is resent and deduplicated.
	restarted := h.makeSync(0)
	h.clock.now = T0.Add(395 * time.Second)
	report, err := restarted.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(h.engine.stored) != 4 || report.Sent != 1 || report.Deduplicated != 2 {
		t.Fatalf("restart report=%+v stored=%d", report, len(h.engine.stored))
	}
	doc := h.store.docs[commercialSourceUsage]
	if doc.trail != doc.cursor {
		t.Fatalf("trail=%s cursor=%s", doc.trail, doc.cursor)
	}
	before := len(h.engine.calls)
	h.clock.now = h.clock.now.Add(600 * time.Second)
	if _, err := restarted.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.engine.calls) != before {
		t.Fatal("nothing should be sent once the trail passed the range")
	}
}

func TestCommercialSyncInProcessSeenRowsNotResent(t *testing.T) {
	T0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	S0 := T0.Unix()
	owner := &commercialOwner{ID: commercialTestOwner, Plan: "premium"}
	h := newCommercialTestHarness(t, map[string]*commercialOwner{"533538623": owner}, nil)
	h.usage.rows = append(h.usage.rows,
		commercialTestUsageRow(commercialTestID(S0+10, 1), T0.Add(10*time.Second), nil),
		commercialTestUsageRow(commercialTestID(S0+20, 1), T0.Add(20*time.Second), nil),
	)
	h.clock.now = T0.Add(100 * time.Second)
	syncState := h.makeSync(0)
	if _, err := syncState.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.usage.rows = append(h.usage.rows, commercialTestUsageRow(commercialTestID(S0+15, 2), T0.Add(15*time.Second), nil))
	h.clock.now = T0.Add(20*time.Second + 60*time.Second + 300*time.Second + 1000*time.Millisecond)
	report, err := syncState.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Sent != 1 || report.Deduplicated != 0 || len(h.engine.calls) != 2 {
		t.Fatalf("report=%+v calls=%d", report, len(h.engine.calls))
	}
	if syncState.seenSize() != 0 {
		t.Fatalf("seen rows should be forgotten once trail passes: %d", syncState.seenSize())
	}
}

func TestCommercialSyncCursorRaceAndBatchLimits(t *testing.T) {
	T0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	S0 := T0.Unix()
	owner := &commercialOwner{ID: commercialTestOwner, Plan: "premium"}
	h := newCommercialTestHarness(t, map[string]*commercialOwner{"533538623": owner}, nil)
	for n := int64(1); n <= 250; n++ {
		h.usage.rows = append(h.usage.rows, commercialTestUsageRow(commercialTestID(S0+1, n), T0.Add(time.Second), nil))
	}
	h.clock.now = T0.Add(70 * time.Second)
	syncState := h.makeSync(300)
	h.store.races = 1
	report, err := syncState.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sizes := make([]int, len(h.engine.calls))
	for i, call := range h.engine.calls {
		sizes[i] = len(call)
	}
	if !report.Failed || report.Error != "cursor_race" || syncState.consecutiveFailures() != 0 {
		t.Fatalf("race report: %+v", report)
	}
	if fmt.Sprint(sizes) != "[100 100 50]" {
		t.Fatalf("batch sizes = %v", sizes)
	}
	report, err = syncState.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Deduplicated != 250 || report.Sent != 0 || h.store.docs[commercialSourceUsage].cursor != commercialTestID(S0+1, 250) {
		t.Fatalf("recovery report: %+v state=%+v", report, h.store.docs[commercialSourceUsage])
	}
}

func TestCommercialSyncFullReadRequestsAnotherPassAndBacklog(t *testing.T) {
	T0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	S0 := T0.Unix()
	owner := &commercialOwner{ID: commercialTestOwner, Plan: "premium"}
	h := newCommercialTestHarness(t, map[string]*commercialOwner{"533538623": owner}, nil)
	for n := int64(1); n <= 3; n++ {
		h.usage.rows = append(h.usage.rows, commercialTestUsageRow(commercialTestID(S0+1, n), T0.Add(time.Second), nil))
	}
	h.clock.now = T0.Add(70 * time.Second)
	syncState := h.makeSync(2)
	report, err := syncState.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !report.More {
		t.Fatal("full read should request another pass")
	}
	backlog, err := syncState.backlog(context.Background(), 10000)
	if err != nil {
		t.Fatal(err)
	}
	if backlog[commercialSourceUsage] != 1 || backlog[commercialSourcePolar] != 0 {
		t.Fatalf("backlog after first pass = %v", backlog)
	}
	report, err = syncState.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.More || len(h.engine.stored) != 3 {
		t.Fatalf("second pass report=%+v stored=%d", report, len(h.engine.stored))
	}
	backlog, err = syncState.backlog(context.Background(), 10000)
	if err != nil {
		t.Fatal(err)
	}
	if backlog[commercialSourceUsage] != 0 {
		t.Fatalf("backlog after second pass = %v", backlog)
	}
}

func TestCommercialSyncScanMarksThrottleAndFailure(t *testing.T) {
	T0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	S0 := T0.Unix()
	owner := &commercialOwner{ID: commercialTestOwner, Plan: "premium"}
	h := newCommercialTestHarness(t, map[string]*commercialOwner{"533538623": owner}, nil)
	h.clock.now = T0
	syncState := h.makeSync(0)
	if _, err := syncState.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.store.scans) != 2 {
		t.Fatalf("initial scan marks = %d", len(h.store.scans))
	}
	for _, scan := range h.store.scans {
		if scan.at.Sub(scan.through) != 60*time.Second {
			t.Fatalf("initial mark delta = %s", scan.at.Sub(scan.through))
		}
	}
	h.usage.rows = append(h.usage.rows,
		commercialTestUsageRow(commercialTestID(S0+1, 1), T0.Add(time.Second), nil),
		commercialTestUsageRow(commercialTestID(S0+2, 1), T0.Add(2*time.Second), nil),
	)
	h.clock.now = T0.Add(70 * time.Second)
	h.store.scans = nil
	if _, err := syncState.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.store.scans) != 2 {
		t.Fatalf("marks after send = %d", len(h.store.scans))
	}
	for _, scan := range h.store.scans {
		if !scan.at.Equal(T0.Add(70*time.Second)) || !scan.through.Equal(T0.Add(10*time.Second)) {
			t.Fatalf("mark at=%v through=%v", scan.at, scan.through)
		}
	}
	h.clock.now = T0.Add(80 * time.Second)
	h.store.scans = nil
	if _, err := syncState.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.store.scans) != 0 {
		t.Fatalf("marks must be throttled for 30s: %d", len(h.store.scans))
	}
	h.usage.rows = append(h.usage.rows, commercialTestUsageRow(commercialTestID(S0+30, 1), T0.Add(30*time.Second), nil))
	h.clock.now = T0.Add(120 * time.Second)
	h.engine.script = append(h.engine.script, commercialDeliveryOutcome{Kind: commercialOutcomeRetry, Code: "http_503"})
	h.store.scans = nil
	report, err := syncState.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !report.Failed || len(h.store.scans) != 1 || h.store.scans[0].source != commercialSourcePolar {
		t.Fatalf("failed source must not be marked: report=%+v scans=%+v", report, h.store.scans)
	}
	h.clock.now = T0.Add(200 * time.Second)
	h.store.scans = nil
	h.store.scanErr = errors.New("down")
	report, err = syncState.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Failed || !h.hasWarning("growth commercial scan mark failed") {
		t.Fatalf("scan mark failure must not fail pass: report=%+v warnings=%v", report, *h.warnings)
	}
}
