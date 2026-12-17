package growth

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"
)

// Bounded, durable projection of local billing records to the growth engine's
// POST /v1/commercial/events. Mirrors commercial_sync.ts:
//   - per-source cursors advance only after a positive ACK;
//   - the main lane reads rows older than lagMs, the trailing lane re-reads the
//     overlap and sends only rows this process never resolved;
//   - 400/409/413 batches split to isolate the refused event, which is dropped
//     and counted; transient failures stop without moving, halts set halted;
//   - event IDs are stable per source row, so retries are deduplicated.

const (
	commercialSourcePolar = "polar"
	commercialSourceUsage = "usage"

	commercialLaneCursor = "cursor"
	commercialLaneTrail  = "trail"

	commercialDefaultLagMs       int64 = 60_000
	commercialDefaultOverlapMs   int64 = 300_000
	commercialDefaultReadLimit   int64 = 200
	commercialDefaultMaxRequests int64 = 30
	commercialDefaultBudgetMs    int64 = 20_000
	commercialDefaultMaxSeen     int64 = 200_000
	commercialDefaultScanMarkMs  int64 = 30_000
	commercialDefaultBacklogCap        = 10_000

	commercialOutcomeOK       = "ok"
	commercialOutcomeRejected = "rejected"
	commercialOutcomeRetry    = "retry"
	commercialOutcomeHalt     = "halt"
	commercialOutcomeInternal = "internal"
	commercialStopRetry       = "retry"
	commercialStopHalt        = "halt"
	commercialStopBudget      = "budget"
	commercialStopRace        = "race"
)

func commercialIsHexID(value string) bool {
	return len(value) == 24 && growthHex(value, 24)
}

func commercialFloorDiv(a, b int64) int64 {
	if a >= 0 {
		return a / b
	}
	return -((-a + b - 1) / b)
}

func commercialIDAtSeconds(seconds int64) string {
	if seconds < 0 {
		seconds = 0
	}
	if seconds > 0xffffffff {
		seconds = 0xffffffff
	}
	return fmt.Sprintf("%08x", uint64(seconds)) + "0000000000000000"
}

func commercialIDAt(ms int64) string {
	// Mirrors idAtSeconds(ms / 1000): floor toward -Infinity like JS floor.
	return commercialIDAtSeconds(commercialFloorDiv(ms, 1000))
}

func commercialIDTime(id string) int64 {
	if len(id) < 8 {
		return 0
	}
	seconds, err := strconv.ParseInt(id[:8], 16, 64)
	if err != nil {
		return 0
	}
	return seconds * 1000
}

func commercialMinID(a, b string) string {
	if a < b {
		return a
	}
	return b
}

type commercialCutoff struct {
	ID string
	At time.Time
}

// commercialCutoffFor is the first-run cutoff: the next whole second after
// start, so nothing stored before it qualifies.
func commercialCutoffFor(startedAt time.Time) commercialCutoff {
	ms := startedAt.UnixMilli()
	id := commercialIDAtSeconds(int64(math.Ceil(float64(ms) / 1000)))
	return commercialCutoff{ID: id, At: startedAt}
}

// commercialSource is one read-only source of local billing records. Rows are
// fetched ascending by 24-hex _id; ids are only valid in (after, before).
type commercialRow struct {
	ID   string
	Data any
}

type commercialSource struct {
	Name    string
	Read    func(ctx context.Context, after, before string, limit int) ([]commercialRow, error)
	IDs     func(ctx context.Context, after, before string, limit int) ([]string, error)
	ByIDs   func(ctx context.Context, ids []string) ([]commercialRow, error)
	Count   func(ctx context.Context, after, before string, cap int) (int64, error)
	Project func(row commercialRow, cutoffAt time.Time) commercialProjection
}

type commercialLaneState struct {
	Cursor   string
	Trail    string
	CutoffAt time.Time
}

type commercialDeliveryStatus struct {
	Failures  int64
	LastError *string
	Halted    bool
}

type commercialStateStore interface {
	Open(ctx context.Context, source string, cutoff commercialCutoff) (commercialLaneState, error)
	Advance(ctx context.Context, source, lane, from, to string, totals map[string]int64) (bool, error)
	Note(ctx context.Context, source string, totals map[string]int64, status *commercialDeliveryStatus) error
}

type commercialScanMarker interface {
	Scanned(ctx context.Context, source string, at, through time.Time) error
}

type commercialOwnerDirectory interface {
	Resolve(ctx context.Context, keys []commercialOwnerKey) (map[string]*commercialOwner, error)
	Vetoed(ctx context.Context, refs []string) (map[string]bool, error)
}

type commercialDeliveryOutcome struct {
	Kind         string
	Accepted     int
	Deduplicated int
	Status       int
	Code         string
}

type commercialDeliveryFunc func(ctx context.Context, bodies []string) (commercialDeliveryOutcome, error)

type commercialSyncDeps struct {
	Sources   []commercialSource
	Directory commercialOwnerDirectory
	Store     commercialStateStore
	Deliver   commercialDeliveryFunc
	IDs       *commercialIDs
}

type commercialSyncOptions struct {
	StartedAt   time.Time
	LagMs       *int64
	OverlapMs   *int64
	ReadLimit   *int64
	MaxRequests *int64
	BudgetMs    *int64
	MaxSeen     *int64
	ScanMarkMs  *int64
	Now         func() time.Time
	Warn        func(message string, fields map[string]any)
}

type commercialSyncReport struct {
	Sent         int
	Deduplicated int
	Rejected     int
	Skipped      int
	Requests     int
	More         bool
	Failed       bool
	Halted       bool
	Error        string
}

type commercialSyncItem struct {
	ID     string
	Events []commercialSerializedEvent
	Skip   commercialSkipReason
}

type commercialStop struct {
	kind string
	code string
}

func commercialNumOption(v *int64, min, max, fallback int64) int64 {
	if v == nil || *v < min || *v > max {
		return fallback
	}
	return *v
}

type commercialSeenSet struct {
	order []string
	set   map[string]bool
}

func newCommercialSeenSet() *commercialSeenSet {
	return &commercialSeenSet{set: map[string]bool{}}
}

func (s *commercialSeenSet) add(id string) {
	if s.set[id] {
		return
	}
	s.set[id] = true
	s.order = append(s.order, id)
}

func (s *commercialSeenSet) size() int { return len(s.order) }

func (s *commercialSeenSet) trim(maxSeen int64) {
	for int64(s.size()) > maxSeen && len(s.order) > 0 {
		id := s.order[0]
		s.order = s.order[1:]
		delete(s.set, id)
	}
}

func (s *commercialSeenSet) forget(upTo string) {
	kept := 0
	for kept < len(s.order) {
		id := s.order[kept]
		if id > upTo {
			break
		}
		delete(s.set, id)
		kept++
	}
	if kept > 0 {
		s.order = append([]string(nil), s.order[kept:]...)
	}
}

type commercialSync struct {
	deps        commercialSyncDeps
	now         func() time.Time
	lagMs       int64
	overlapMs   int64
	readLimit   int
	maxRequests int64
	budgetMs    int64
	maxSeen     int64
	scanMarkMs  int64
	markedAt    map[string]int64
	warn        func(message string, fields map[string]any)
	cutoff      commercialCutoff
	states      map[string]*commercialLaneState
	seen        map[string]*commercialSeenSet
	failures    int64
	statusClean bool
}

func newCommercialSync(deps commercialSyncDeps, opts commercialSyncOptions) *commercialSync {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	warn := opts.Warn
	if warn == nil {
		warn = func(string, map[string]any) {}
	}
	return &commercialSync{
		deps:        deps,
		now:         nowFn,
		lagMs:       commercialNumOption(opts.LagMs, 0, 86_400_000, commercialDefaultLagMs),
		overlapMs:   commercialNumOption(opts.OverlapMs, 0, 86_400_000, commercialDefaultOverlapMs),
		readLimit:   int(commercialNumOption(opts.ReadLimit, 1, 1_000, commercialDefaultReadLimit)),
		maxRequests: commercialNumOption(opts.MaxRequests, 1, 1_000, commercialDefaultMaxRequests),
		budgetMs:    commercialNumOption(opts.BudgetMs, 1, 600_000, commercialDefaultBudgetMs),
		maxSeen:     commercialNumOption(opts.MaxSeen, 1, 10_000_000, commercialDefaultMaxSeen),
		scanMarkMs:  commercialNumOption(opts.ScanMarkMs, 0, 3_600_000, commercialDefaultScanMarkMs),
		markedAt:    map[string]int64{},
		warn:        warn,
		cutoff:      commercialCutoffFor(opts.StartedAt),
		states:      map[string]*commercialLaneState{},
		seen:        map[string]*commercialSeenSet{},
	}
}

func (s *commercialSync) nowMs() int64 { return s.now().UnixMilli() }

func (s *commercialSync) state(ctx context.Context, source *commercialSource) (*commercialLaneState, error) {
	if existing, ok := s.states[source.Name]; ok {
		return existing, nil
	}
	opened, err := s.deps.Store.Open(ctx, source.Name, s.cutoff)
	if err != nil {
		return nil, err
	}
	if !commercialIsHexID(opened.Cursor) || !commercialIsHexID(opened.Trail) || opened.Trail > opened.Cursor || opened.CutoffAt.IsZero() {
		return nil, fmt.Errorf("invalid commercial cursor state for %s", source.Name)
	}
	state := &opened
	s.states[source.Name] = state
	return state, nil
}

func (s *commercialSync) remember(source string, ids []string) {
	set := s.seen[source]
	if set == nil {
		set = newCommercialSeenSet()
		s.seen[source] = set
	}
	for _, id := range ids {
		set.add(id)
	}
	set.trim(s.maxSeen)
}

func (s *commercialSync) forget(source, upTo string) {
	set := s.seen[source]
	if set == nil {
		return
	}
	set.forget(upTo)
}

func (s *commercialSync) consecutiveFailures() int64 { return s.failures }

func (s *commercialSync) seenSize() int {
	total := 0
	for _, set := range s.seen {
		total += set.size()
	}
	return total
}

func (s *commercialSync) project(ctx context.Context, source *commercialSource, rows []commercialRow, lane *commercialLaneState) ([]commercialSyncItem, error) {
	type commercialProjectedRow struct {
		id string
		p  commercialProjection
	}
	projected := make([]commercialProjectedRow, 0, len(rows))
	for _, row := range rows {
		p := commercialSafeProject(source, row, lane.CutoffAt)
		projected = append(projected, commercialProjectedRow{id: row.ID, p: p})
	}
	keys := make([]commercialOwnerKey, 0)
	seenKeys := map[string]bool{}
	for _, entry := range projected {
		if entry.p.Draft != nil {
			keyID := commercialOwnerKeyID(entry.p.Owner)
			if !seenKeys[keyID] {
				seenKeys[keyID] = true
				keys = append(keys, entry.p.Owner)
			}
		}
	}
	owners := map[string]*commercialOwner{}
	if len(keys) > 0 {
		resolved, err := s.deps.Directory.Resolve(ctx, keys)
		if err != nil {
			return nil, err
		}
		if resolved != nil {
			owners = resolved
		}
	}
	refs := make([]string, 0, len(keys))
	seenRefs := map[string]bool{}
	for _, key := range keys {
		owner := owners[commercialOwnerKeyID(key)]
		if owner == nil {
			continue
		}
		ref, err := s.deps.IDs.creatorRef(owner.ID)
		if err != nil {
			return nil, err
		}
		if !seenRefs[ref] {
			seenRefs[ref] = true
			refs = append(refs, ref)
		}
	}
	vetoed := map[string]bool{}
	if len(refs) > 0 {
		blocked, err := s.deps.Directory.Vetoed(ctx, refs)
		if err != nil {
			return nil, err
		}
		if blocked != nil {
			vetoed = blocked
		}
	}
	items := make([]commercialSyncItem, 0, len(projected))
	for _, entry := range projected {
		item := commercialSyncItem{ID: entry.id}
		p := entry.p
		if p.Skip != "" {
			item.Skip = p.Skip
		} else {
			owner := owners[commercialOwnerKeyID(p.Owner)]
			if owner == nil {
				item.Skip = commercialSkipUnowned
			} else {
				ref, err := s.deps.IDs.creatorRef(owner.ID)
				if err != nil {
					return nil, err
				}
				if vetoed[ref] {
					item.Skip = commercialSkipVetoed
				} else {
					event, err := commercialFinalizeEvent(p, *owner, s.deps.IDs)
					if err != nil {
						if validationErr, ok := err.(*commercialValidationError); ok {
							item.Skip = commercialSkipInvalid
							eventType := ""
							if p.Draft != nil {
								eventType = p.Draft.Type
							}
							s.warn("growth commercial event invalid", map[string]any{"type": eventType, "field": validationErr.Field})
						} else {
							return nil, err
						}
					} else {
						item.Events = []commercialSerializedEvent{event}
					}
				}
			}
		}
		items = append(items, item)
	}
	return items, nil
}

func commercialSafeProject(source *commercialSource, row commercialRow, cutoffAt time.Time) (projection commercialProjection) {
	projection = commercialProjection{Skip: commercialSkipInvalid}
	defer func() {
		if recover() != nil {
			projection = commercialProjection{Skip: commercialSkipInvalid}
		}
	}()
	if source.Project == nil {
		return projection
	}
	return source.Project(row, cutoffAt)
}

func (s *commercialSync) pass(ctx context.Context) (commercialSyncReport, error) {
	report := commercialSyncReport{}
	deadline := s.nowMs() + s.budgetMs
	run := &commercialStopHolder{}
	through := map[string]int64{}
	scanned := map[string]int64{}
	scannedOrder := make([]string, 0, len(s.deps.Sources))

	canSend := func() bool {
		return ctx.Err() == nil && run.stop == nil && int64(report.Requests) < s.maxRequests && s.nowMs() < deadline
	}

	type commercialFlatEvent struct {
		key       string
		body      string
		eventType string
	}
	var send func(chunk []commercialFlatEvent, verdicts map[string]string, totals map[string]int64) error
	send = func(chunk []commercialFlatEvent, verdicts map[string]string, totals map[string]int64) error {
		if !canSend() {
			if run.stop == nil {
				run.stop = &commercialStop{kind: commercialStopBudget, code: "budget"}
			}
			return nil
		}
		report.Requests++
		bodies := make([]string, len(chunk))
		for i, entry := range chunk {
			bodies[i] = entry.body
		}
		outcome, err := s.deps.Deliver(ctx, bodies)
		if err != nil {
			outcome = commercialDeliveryOutcome{Kind: commercialOutcomeRetry, Code: commercialOutcomeInternal}
		}
		switch outcome.Kind {
		case commercialOutcomeOK:
			for _, entry := range chunk {
				verdicts[entry.key] = commercialOutcomeOK
			}
			report.Sent += outcome.Accepted
			report.Deduplicated += outcome.Deduplicated
			totals["accepted"] = totals["accepted"] + int64(outcome.Accepted)
			totals["deduplicated"] = totals["deduplicated"] + int64(outcome.Deduplicated)
			return nil
		case commercialOutcomeRejected:
			if len(chunk) == 1 {
				verdicts[chunk[0].key] = commercialOutcomeRejected
				report.Rejected++
				totals["rejected"] = totals["rejected"] + 1
				s.warn("growth commercial event refused", map[string]any{"type": chunk[0].eventType, "status": outcome.Status})
				return nil
			}
			mid := (len(chunk) + 1) / 2
			if err := send(chunk[:mid], verdicts, totals); err != nil {
				return err
			}
			if run.stop == nil {
				if err := send(chunk[mid:], verdicts, totals); err != nil {
					return err
				}
			}
			return nil
		case commercialOutcomeRetry:
			run.stop = &commercialStop{kind: commercialStopRetry, code: outcome.Code}
			return nil
		case commercialOutcomeHalt:
			run.stop = &commercialStop{kind: commercialStopHalt, code: outcome.Code}
			return nil
		default:
			run.stop = &commercialStop{kind: commercialStopRetry, code: commercialOutcomeInternal}
			return nil
		}
	}

	deliverItems := func(items []commercialSyncItem, totals map[string]int64) (int, error) {
		flat := make([]commercialFlatEvent, 0, len(items))
		for i, item := range items {
			for j, event := range item.Events {
				body, err := event.Body()
				if err != nil {
					return 0, err
				}
				flat = append(flat, commercialFlatEvent{
					key:       strconv.Itoa(i) + "/" + strconv.Itoa(j),
					body:      body,
					eventType: event.Type(),
				})
			}
		}
		verdicts := map[string]string{}
		chunk := make([]commercialFlatEvent, 0, commercialMaxBatchEvents)
		bytes := len(`{"events":[]}`)
		flush := func() error {
			if len(chunk) > 0 && run.stop == nil {
				if err := send(chunk, verdicts, totals); err != nil {
					return err
				}
			}
			chunk = chunk[:0]
			bytes = len(`{"events":[]}`)
			return nil
		}
		for _, entry := range flat {
			size := len([]byte(entry.body))
			if len(chunk) > 0 {
				size++
			}
			if len(chunk) >= commercialMaxBatchEvents || (len(chunk) > 0 && bytes+size > commercialMaxBatchBytes) {
				if err := flush(); err != nil {
					return 0, err
				}
			}
			if run.stop != nil {
				break
			}
			chunk = append(chunk, entry)
			bytes += len([]byte(entry.body))
			if len(chunk) > 1 {
				bytes++
			}
		}
		if err := flush(); err != nil {
			return 0, err
		}
		resolved := 0
		for i, item := range items {
			allResolved := true
			for j := range item.Events {
				if _, ok := verdicts[strconv.Itoa(i)+"/"+strconv.Itoa(j)]; !ok {
					allResolved = false
					break
				}
			}
			if !allResolved {
				break
			}
			if item.Skip != "" {
				report.Skipped++
				key := "skip_" + string(item.Skip)
				totals[key] = totals[key] + 1
			}
			resolved++
		}
		return resolved, nil
	}

	persist := func(source *commercialSource, lane, from, to string, totals map[string]int64) (bool, error) {
		if to > from {
			ok, err := s.deps.Store.Advance(ctx, source.Name, lane, from, to, totals)
			if err != nil {
				return false, err
			}
			if !ok {
				delete(s.states, source.Name)
				run.stop = &commercialStop{kind: commercialStopRace, code: "cursor_race"}
				return false, nil
			}
			if state, exists := s.states[source.Name]; exists {
				if lane == commercialLaneCursor {
					state.Cursor = to
				} else {
					state.Trail = to
				}
			}
		} else if len(totals) > 0 {
			if err := s.deps.Store.Note(ctx, source.Name, totals, nil); err != nil {
				return false, err
			}
		}
		return true, nil
	}

	main := func(source *commercialSource, state *commercialLaneState) (bool, error) {
		before := commercialIDAt(s.nowMs() - s.lagMs)
		from := state.Cursor
		if from >= before {
			through[source.Name] = commercialIDTime(before)
			return false, nil
		}
		if !canSend() {
			return false, nil
		}
		rawRows, err := source.Read(ctx, from, before, s.readLimit)
		if err != nil {
			return false, err
		}
		rows := make([]commercialRow, 0, len(rawRows))
		for _, row := range rawRows {
			if commercialIsHexID(row.ID) && row.ID > from && row.ID < before {
				rows = append(rows, row)
			}
		}
		if len(rows) == 0 {
			through[source.Name] = commercialIDTime(before)
			return false, nil
		}
		totals := map[string]int64{}
		items, err := s.project(ctx, source, rows, state)
		if err != nil {
			return false, err
		}
		resolved, err := deliverItems(items, totals)
		if err != nil {
			return false, err
		}
		done := make([]string, 0, resolved)
		for i := 0; i < resolved && i < len(items); i++ {
			done = append(done, items[i].ID)
		}
		s.remember(source.Name, done)
		to := from
		if len(done) > 0 {
			to = done[len(done)-1]
		}
		ok, err := persist(source, commercialLaneCursor, from, to, totals)
		if err != nil || !ok {
			return false, err
		}
		caughtUp := resolved == len(items) && len(rows) < s.readLimit
		if caughtUp {
			through[source.Name] = commercialIDTime(before)
		} else {
			through[source.Name] = commercialIDTime(to)
		}
		return resolved == len(items) && len(rows) >= s.readLimit, nil
	}

	trail := func(source *commercialSource, state *commercialLaneState) (bool, error) {
		before := commercialMinID(state.Cursor, commercialIDAt(s.nowMs()-s.lagMs-s.overlapMs))
		from := state.Trail
		if from >= before || !canSend() {
			return false, nil
		}
		rawIDs, err := source.IDs(ctx, from, before, s.readLimit)
		if err != nil {
			return false, err
		}
		ids := make([]string, 0, len(rawIDs))
		for _, id := range rawIDs {
			if commercialIsHexID(id) && id > from && id < before {
				ids = append(ids, id)
			}
		}
		known := s.seen[source.Name]
		unseen := make([]string, 0, len(ids))
		unseenSet := map[string]bool{}
		for _, id := range ids {
			if known != nil && known.set[id] {
				continue
			}
			unseen = append(unseen, id)
			unseenSet[id] = true
		}
		rows := make([]commercialRow, 0)
		if len(unseen) > 0 {
			rawRows, err := source.ByIDs(ctx, unseen)
			if err != nil {
				return false, err
			}
			for _, row := range rawRows {
				if commercialIsHexID(row.ID) && unseenSet[row.ID] {
					rows = append(rows, row)
				}
			}
			sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
		}
		totals := map[string]int64{}
		items := make([]commercialSyncItem, 0)
		if len(rows) > 0 {
			items, err = s.project(ctx, source, rows, state)
			if err != nil {
				return false, err
			}
		}
		resolved := 0
		if len(items) > 0 {
			resolved, err = deliverItems(items, totals)
			if err != nil {
				return false, err
			}
		}
		unresolved := map[string]bool{}
		if resolved < len(items) {
			for i := resolved; i < len(items); i++ {
				unresolved[items[i].ID] = true
			}
		}
		to := from
		for _, id := range ids {
			if unresolved[id] {
				break
			}
			to = id
		}
		if len(unresolved) == 0 && len(ids) < s.readLimit {
			to = before
		}
		ok, err := persist(source, commercialLaneTrail, from, to, totals)
		if err != nil || !ok {
			return false, err
		}
		s.forget(source.Name, to)
		return len(unresolved) == 0 && len(ids) >= s.readLimit, nil
	}

	for i := range s.deps.Sources {
		source := &s.deps.Sources[i]
		if run.stop != nil || ctx.Err() != nil {
			break
		}
		state, err := s.state(ctx, source)
		if err != nil {
			return report, err
		}
		moreMain, err := main(source, state)
		if err != nil {
			return report, err
		}
		if run.stop != nil {
			break
		}
		current := s.states[source.Name]
		if current == nil {
			current = state
		}
		moreTrail, err := trail(source, current)
		if err != nil {
			return report, err
		}
		report.More = report.More || moreMain || moreTrail
		if mark, ok := through[source.Name]; ok && (run.stop == nil || run.stop.kind == commercialStopBudget) {
			if _, exists := scanned[source.Name]; !exists {
				scannedOrder = append(scannedOrder, source.Name)
			}
			scanned[source.Name] = mark
		}
	}
	if run.stop != nil && run.stop.kind == commercialStopBudget {
		report.More = true
		run.stop = nil
	}
	if marker, ok := s.deps.Store.(commercialScanMarker); ok {
		at := s.nowMs()
		for _, name := range scannedOrder {
			mark := scanned[name]
			if last, exists := s.markedAt[name]; exists && at-last < s.scanMarkMs {
				continue
			}
			s.markedAt[name] = at
			if err := marker.Scanned(ctx, name, time.UnixMilli(at).UTC(), time.UnixMilli(mark).UTC()); err != nil {
				s.warn("growth commercial scan mark failed", map[string]any{"source": name})
			}
		}
	}
	if run.stop == nil && (int64(report.Requests) >= s.maxRequests || s.nowMs() >= deadline) {
		report.More = true
	}
	if run.stop != nil {
		kind, code := run.stop.kind, run.stop.code
		report.Error = code
		report.Halted = kind == commercialStopHalt
		report.Failed = true
		if kind != commercialStopRace {
			s.failures++
		}
		s.statusClean = false
		status := &commercialDeliveryStatus{Failures: s.failures, LastError: commercialString(code), Halted: report.Halted}
		for i := range s.deps.Sources {
			_ = s.deps.Store.Note(ctx, s.deps.Sources[i].Name, map[string]int64{}, status)
		}
		s.warn("growth commercial pass stopped", map[string]any{"reason": kind, "code": code, "requests": report.Requests})
	} else if report.Requests > 0 && (s.failures != 0 || !s.statusClean) {
		for i := range s.deps.Sources {
			status := &commercialDeliveryStatus{Failures: 0, LastError: nil, Halted: false}
			if err := s.deps.Store.Note(ctx, s.deps.Sources[i].Name, map[string]int64{}, status); err != nil {
				return report, err
			}
		}
		s.failures = 0
		s.statusClean = true
	}
	return report, nil
}

// commercialStopHolder lets closures set the pass stop reason.
type commercialStopHolder struct {
	stop *commercialStop
}

func (s *commercialSync) backlog(ctx context.Context, cap int) (map[string]int64, error) {
	out := map[string]int64{}
	for i := range s.deps.Sources {
		source := &s.deps.Sources[i]
		state, ok := s.states[source.Name]
		if !ok || state == nil {
			continue
		}
		before := commercialIDAt(s.nowMs() - s.lagMs)
		if state.Cursor < before {
			n, err := source.Count(ctx, state.Cursor, before, cap)
			if err != nil {
				return nil, err
			}
			out[source.Name] = n
		} else {
			out[source.Name] = 0
		}
	}
	return out, nil
}
