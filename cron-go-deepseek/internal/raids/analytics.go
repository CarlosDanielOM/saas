package raids

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// Clock is the narrow wall-clock dependency used for leases and heartbeats.
type Clock interface {
	Now() time.Time
}

func clockNow(c Clock) time.Time {
	if c != nil {
		return c.Now()
	}
	return time.Now()
}

// RandomUUID returns a version-4 UUID in the baseline randomUUID() format.
func RandomUUID() string {
	return wire.UUIDv4()
}

// AnalyticsStore is the narrow persistence boundary for raid analytics.
type AnalyticsStore interface {
	QueueSummary(ctx context.Context, channelID string, now time.Time) error
	UpsertHistory(ctx context.Context, id string, setOnInsert map[string]any) error
	ClaimSummary(ctx context.Context, now, wallNow time.Time, owner string, lease time.Duration) (map[string]any, error)
	RenewSummaryLease(ctx context.Context, id, owner string, wallNow time.Time, lease time.Duration) (bool, error)
	AssertSummaryOwner(ctx context.Context, id, owner string, wallNow time.Time) (bool, error)
	FindFollowDue(ctx context.Context, channelID string, rangeStart, now, repairBefore time.Time, limit int) ([]FollowDueRow, error)
	FindNextIncoming(ctx context.Context, channelID string, occurredAt time.Time, id string, now time.Time) (*time.Time, error)
	CountFollowEvents(ctx context.Context, channelID string, from, to, now time.Time) (int64, error)
	MarkRustPending(ctx context.Context, id, owner string, wallNow time.Time) (bool, error)
	BulkSetFollows(ctx context.Context, ops []FollowUpdate) error
	HasPendingFollow(ctx context.Context, channelID string, rangeStart, now, repairBefore time.Time, excludeIDs []string) (bool, error)
	ScanSourceRows(ctx context.Context, channelID string, now time.Time, add func(bson.Raw) error) error
	AggregatePeriod(ctx context.Context, channelID string, days int, now time.Time) (map[string]any, error)
	AggregateReciprocity(ctx context.Context, channelID string, peers []string, now time.Time) (map[string]time.Time, error)
	PublishSummary(ctx context.Context, id, owner string, dirtyAt *time.Time, wallNow time.Time, values map[string]any, unsetNext bool) (bool, error)
	MarkSummaryError(ctx context.Context, id, owner string, dirtyAt *time.Time, wallNow time.Time, next time.Time) error
	ReleaseSummary(ctx context.Context, id, owner string) error
	BacklogHealth(ctx context.Context, now time.Time) (due int64, oldestPresent bool, oldest time.Time, err error)
}

// QueueRaidSummary mirrors queueRaidSummary(channelID).
func QueueRaidSummary(ctx context.Context, store AnalyticsStore, channelID string, now time.Time) error {
	return store.QueueSummary(ctx, channelID, now)
}

func jsonStringOrEmpty(v any) string {
	// JS `v || ''` then String(): falsy values flatten to ''.
	switch x := v.(type) {
	case nil:
		return ""
	case bool:
		if !x {
			return ""
		}
		return "true"
	case string:
		return x
	case int:
		if x == 0 {
			return ""
		}
		return fmt.Sprintf("%d", x)
	case int8:
		if x == 0 {
			return ""
		}
		return fmt.Sprintf("%d", x)
	case int16:
		if x == 0 {
			return ""
		}
		return fmt.Sprintf("%d", x)
	case int32:
		if x == 0 {
			return ""
		}
		return fmt.Sprintf("%d", x)
	case int64:
		if x == 0 {
			return ""
		}
		return fmt.Sprintf("%d", x)
	case uint:
		if x == 0 {
			return ""
		}
		return fmt.Sprintf("%d", x)
	case uint8:
		if x == 0 {
			return ""
		}
		return fmt.Sprintf("%d", x)
	case uint16:
		if x == 0 {
			return ""
		}
		return fmt.Sprintf("%d", x)
	case uint32:
		if x == 0 {
			return ""
		}
		return fmt.Sprintf("%d", x)
	case uint64:
		if x == 0 {
			return ""
		}
		return fmt.Sprintf("%d", x)
	case float32:
		if x == 0 || math.IsNaN(float64(x)) {
			return ""
		}
		return wire.FormatNumber(float64(x))
	case float64:
		if x == 0 || math.IsNaN(x) {
			return ""
		}
		return wire.FormatNumber(x)
	default:
		return fmt.Sprintf("%v", x)
	}
}

func jsTemplateString(v any) string {
	if v == nil {
		return "null"
	}
	return jsStringValue(v)
}

// ApplyRaidAnalyticsEventWithStore ports applyRaidAnalyticsEvent(event).
func ApplyRaidAnalyticsEventWithStore(ctx context.Context, store AnalyticsStore, event bson.M, now time.Time) error {
	if event == nil {
		return nil
	}
	source := doc.String(event, "source")
	channelID := doc.String(event, "channelID")
	eventType := doc.String(event, "type")
	if source != "twitch-eventsub" || channelID == "" || (eventType != "channel.raid.received" && eventType != "channel.raid.sent") {
		return nil
	}
	expiresAt := doc.Time(event, "expiresAt")
	if !expiresAt.IsZero() && !expiresAt.After(now) {
		return nil
	}
	payload := doc.Map(event, "payload")
	raw := doc.Map(payload, "event")
	outgoing := eventType == "channel.raid.sent"
	var peerRaw any
	var loginKey, nameKey string
	if outgoing {
		if raw != nil {
			peerRaw = raw["to_broadcaster_user_id"]
		}
		loginKey, nameKey = "to_broadcaster_user_login", "to_broadcaster_user_name"
	} else {
		if raw != nil {
			peerRaw = raw["from_broadcaster_user_id"]
		}
		loginKey, nameKey = "from_broadcaster_user_login", "from_broadcaster_user_name"
	}
	peerID := jsonStringOrEmpty(peerRaw)
	if peerID == "" {
		return errors.New("Invalid raid history payload")
	}
	if raw == nil {
		return errors.New("Invalid raid history payload")
	}
	viewersVal, hasViewers := raw["viewers"]
	if !hasViewers {
		return errors.New("Invalid raid history payload")
	}
	viewersNum := jsToNumber(viewersVal)
	if math.IsNaN(viewersNum) || math.IsInf(viewersNum, 0) {
		return errors.New("Invalid raid history payload")
	}
	eventKeyVal, hasEventKey := event["eventKey"]
	eventKey := "undefined"
	if hasEventKey {
		eventKey = jsTemplateString(eventKeyVal)
	}
	id := wire.SHA256Hex([]byte(channelID + ":" + eventKey))
	direction := "incoming"
	if outgoing {
		direction = "outgoing"
	}
	peerLogin := truncateRunes(jsonStringOrEmpty(raw[loginKey]), 64)
	peerName := truncateRunes(jsonStringOrEmpty(raw[nameKey]), 64)
	viewers := math.Max(0, viewersNum)
	occurredAt := doc.Time(event, "occurredAt")
	setOnInsert := map[string]any{
		"channelID":         channelID,
		"direction":         direction,
		"peerID":            peerID,
		"peerLogin":         peerLogin,
		"peerName":          peerName,
		"viewers":           viewers,
		"occurredAt":        occurredAt,
		"expiresAt":         expiresAt,
		"followsAfter":      nil,
		"followsComputedAt": nil,
	}
	if err := store.UpsertHistory(ctx, id, setOnInsert); err != nil {
		return err
	}
	return store.QueueSummary(ctx, channelID, now)
}

// ApplyRaidAnalyticsEvent is the shared entry point for the domain-events
// consumer: applyRaidAnalyticsEvent(event) from raid_analytics.ts.
func ApplyRaidAnalyticsEvent(ctx context.Context, env *platform.Env, event bson.M) error {
	if env == nil {
		return errors.New("raid analytics: missing environment")
	}
	db, err := env.Mongo.Database(ctx, "raid-analytics")
	if err != nil {
		return err
	}
	store := NewMongoAnalyticsStore(db)
	return ApplyRaidAnalyticsEventWithStore(ctx, store, event, clockNow(env.Clock))
}

func timedPhase(phases map[string]float64, key string, work func() error) error {
	started := time.Now()
	err := work()
	elapsed := float64(time.Since(started)) / float64(time.Millisecond)
	if elapsed > MaxMetric {
		elapsed = MaxMetric
	}
	phases[key] = math.Min(phases[key]+elapsed, MaxMetric)
	return err
}

type summaryHeartbeat struct {
	mu     sync.Mutex
	lost   bool
	stopCh chan struct{}
	doneCh chan struct{}
	once   sync.Once
}

func (h *summaryHeartbeat) isLost() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lost
}

func (h *summaryHeartbeat) markLost() {
	h.mu.Lock()
	h.lost = true
	h.mu.Unlock()
}

func startHeartbeat(ctx context.Context, store AnalyticsStore, id, owner string, clock Clock, lease time.Duration) *summaryHeartbeat {
	h := &summaryHeartbeat{stopCh: make(chan struct{}), doneCh: make(chan struct{})}
	go func() {
		defer close(h.doneCh)
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-h.stopCh:
				return
			case <-ticker.C:
				renewed, err := store.RenewSummaryLease(ctx, id, owner, clockNow(clock), lease)
				if err != nil || !renewed {
					h.markLost()
					return
				}
			}
		}
	}()
	return h
}

func (h *summaryHeartbeat) stop() {
	h.once.Do(func() { close(h.stopCh) })
	<-h.doneCh
}

func (h *summaryHeartbeat) assertOwner(ctx context.Context, store AnalyticsStore, id, owner string, clock Clock) error {
	if h.isLost() {
		return ErrProjectionLeaseLost
	}
	ok, err := store.AssertSummaryOwner(ctx, id, owner, clockNow(clock))
	if err != nil {
		return err
	}
	if !ok || h.isLost() {
		return ErrProjectionLeaseLost
	}
	return nil
}

func optionalMapTime(raw map[string]any, key string) *time.Time {
	if raw == nil {
		return nil
	}
	v, ok := raw[key]
	if !ok || v == nil {
		return nil
	}
	switch t := v.(type) {
	case time.Time:
		copy := t
		return &copy
	case *time.Time:
		if t == nil {
			return nil
		}
		copy := *t
		return &copy
	case bson.DateTime:
		copy := t.Time()
		return &copy
	default:
		return nil
	}
}

func parseRefreshState(raw map[string]any) *RefreshState {
	if raw == nil {
		return nil
	}
	versionVal, ok := raw["version"]
	if !ok {
		return nil
	}
	version := 0
	if n, ok := versionVal.(int32); ok {
		version = int(n)
	} else if n, ok := versionVal.(int64); ok {
		version = int(n)
	} else if n, ok := versionVal.(int); ok {
		version = n
	} else if n, ok := versionVal.(float64); ok && math.Trunc(n) == n {
		version = int(n)
	}
	if version != 1 {
		return nil
	}
	state := &RefreshState{
		Version:          1,
		Fingerprint:      doc.String(raw, "fingerprint"),
		NextSourceAt:     optionalMapTime(raw, "nextSourceAt"),
		NextRepairAt:     optionalMapTime(raw, "nextRepairAt"),
		NextOpenAt:       optionalMapTime(raw, "nextOpenAt"),
		DirtyAt:          optionalMapTime(raw, "dirtyAt"),
		HasFollowWindows: doc.Bool(raw, "hasFollowWindows"),
	}
	return state
}

func parseSummaryState(id string, raw bson.M) *SummaryState {
	if raw == nil {
		return nil
	}
	state := &SummaryState{
		ID:            id,
		DirtyAt:       optionalMapTime(raw, "dirtyAt"),
		NextRefreshAt: optionalMapTime(raw, "nextRefreshAt"),
		LeaseUntil:    optionalMapTime(raw, "leaseUntil"),
		Owner:         doc.String(raw, "owner"),
		Error:         doc.Bool(raw, "error"),
		RustPending:   doc.Bool(raw, "rustPending"),
	}
	if payloadVal, ok := raw["payload"]; ok && payloadVal != nil {
		if m := doc.Map(payloadVal); m != nil {
			state.Payload = map[string]any(m)
			state.PayloadPresent = true
		}
	}
	if rustVal, ok := raw["rustRefresh"]; ok && rustVal != nil {
		if m := doc.Map(rustVal); m != nil {
			state.RustRefresh = parseRefreshState(m)
			state.RustRefreshRaw = map[string]any(m)
		}
	}
	return state
}

func refreshStateDocument(state RefreshState) bson.M {
	var nextSource, nextRepair, nextOpen, dirty any
	if state.NextSourceAt != nil {
		nextSource = *state.NextSourceAt
	}
	if state.NextRepairAt != nil {
		nextRepair = *state.NextRepairAt
	}
	if state.NextOpenAt != nil {
		nextOpen = *state.NextOpenAt
	}
	if state.DirtyAt != nil {
		dirty = *state.DirtyAt
	}
	return bson.M{
		"version":          1,
		"fingerprint":      state.Fingerprint,
		"nextSourceAt":     nextSource,
		"nextRepairAt":     nextRepair,
		"nextOpenAt":       nextOpen,
		"dirtyAt":          dirty,
		"hasFollowWindows": state.HasFollowWindows,
	}
}

func followDueFilter(channelID string, rangeStart, now, repairBefore time.Time) bson.M {
	return bson.M{
		"channelID":  channelID,
		"direction":  "incoming",
		"occurredAt": bson.M{"$gte": rangeStart, "$lte": now},
		"expiresAt":  bson.M{"$gt": now},
		"$or": []bson.M{
			{"followsComputedAt": nil},
			{"followsComputedAt": bson.M{"$lte": repairBefore}},
		},
	}
}

type followResult struct {
	update     FollowValuesResult
	nextOpenAt *time.Time
}

func refreshFollowCounts(ctx context.Context, store AnalyticsStore, clock Clock, heartbeat *summaryHeartbeat, channelID, owner string, now time.Time, phases map[string]float64) (changed bool, pending bool, nextOpenAt *time.Time, err error) {
	rangeStart := RaidRangeStart(30, now)
	repairBefore := now.Add(-time.Duration(RepairMs) * time.Millisecond)
	var ids []string
	var operations []FollowUpdate
	err = timedPhase(phases, "followQueriesMs", func() error {
		rows, err := store.FindFollowDue(ctx, channelID, rangeStart, now, repairBefore, 25)
		if err != nil {
			return err
		}
		for offset := 0; offset < len(rows); offset += 5 {
			if err := heartbeat.assertOwner(ctx, store, channelID, owner, clock); err != nil {
				return err
			}
			end := offset + 5
			if end > len(rows) {
				end = len(rows)
			}
			chunk := rows[offset:end]
			results := make([]followResult, len(chunk))
			errs := make([]error, len(chunk))
			var wg sync.WaitGroup
			for i, row := range chunk {
				wg.Add(1)
				go func(index int, row FollowDueRow) {
					defer wg.Done()
					if row.ID == "" {
						errs[index] = invalidProjection()
						return
					}
					next, err := store.FindNextIncoming(ctx, channelID, row.OccurredAt, row.ID, now)
					if err != nil {
						errs[index] = err
						return
					}
					window := RaidFollowWindow(row.OccurredAt, next, now)
					count, err := store.CountFollowEvents(ctx, channelID, row.OccurredAt, window.End, now)
					if err != nil {
						errs[index] = err
						return
					}
					update := RaidFollowValues(row, count, window.End, window.Computed)
					var open *time.Time
					if window.Computed.UnixMilli() == 0 {
						candidate := now.UnixMilli() + 60000
						windowEnd := row.OccurredAt.UnixMilli() + WindowMs
						if windowEnd < candidate {
							candidate = windowEnd
						}
						if next != nil && next.UnixMilli() < candidate {
							candidate = next.UnixMilli()
						}
						t := time.UnixMilli(candidate).UTC()
						open = &t
					}
					results[index] = followResult{update: update, nextOpenAt: open}
				}(i, row)
			}
			wg.Wait()
			for i := range chunk {
				if errs[i] != nil {
					return errs[i]
				}
			}
			for i, row := range chunk {
				result := results[i]
				changed = changed || result.update.Changed
				nextOpenAt = earliestDate(nextOpenAt, result.nextOpenAt)
				if len(result.update.Values) > 0 {
					operations = append(operations, FollowUpdate{ID: row.ID, Values: result.update.Values})
				}
				ids = append(ids, row.ID)
			}
		}
		return nil
	})
	if err != nil {
		return false, false, nil, err
	}
	if len(operations) > 0 {
		err = timedPhase(phases, "followWriteMs", func() error {
			if err := heartbeat.assertOwner(ctx, store, channelID, owner, clock); err != nil {
				return err
			}
			if changed {
				marked, err := store.MarkRustPending(ctx, channelID, owner, clockNow(clock))
				if err != nil {
					return err
				}
				if !marked {
					return ErrProjectionLeaseLost
				}
			}
			return store.BulkSetFollows(ctx, operations)
		})
		if err != nil {
			return false, false, nil, err
		}
	}
	err = timedPhase(phases, "followQueriesMs", func() error {
		pending, err = store.HasPendingFollow(ctx, channelID, rangeStart, now, repairBefore, ids)
		return err
	})
	if err != nil {
		return false, false, nil, err
	}
	return changed, pending, nextOpenAt, nil
}

// ProjectRaidSummaryOnceObserved ports projectRaidSummaryOnceObserved(now).
func ProjectRaidSummaryOnceObserved(ctx context.Context, store AnalyticsStore, now time.Time, clock Clock) (ProjectionResult, error) {
	phases := map[string]float64{}
	owner := RandomUUID()
	channels := 0
	var rawState bson.M
	var claimErr error
	if err := timedPhase(phases, "claimMs", func() error {
		rawState, claimErr = store.ClaimSummary(ctx, now, clockNow(clock), owner, time.Duration(LeaseMs)*time.Millisecond)
		return claimErr
	}); err != nil {
		return ProjectionResult{}, &RaidProjectionError{Cause: err, Durations: phases, Channels: channels}
	}
	if rawState == nil {
		return ProjectionResult{Channels: channels, Published: 0, Phases: phases}, nil
	}
	channels = 1
	id := doc.String(rawState, "_id")
	state := parseSummaryState(id, rawState)
	if state == nil || state.ID == "" {
		// `if (!id) throw` happens inside the inner try after claiming; keep
		// that classification by letting the inner block fail.
		state = &SummaryState{ID: ""}
	}
	heartbeat := startHeartbeat(ctx, store, id, owner, clock, time.Duration(LeaseMs)*time.Millisecond)
	published := 0
	var failure error
	failed := false
	func() {
		defer func() {
			if failure != nil {
				failed = true
			}
		}()
		innerErr := func() error {
			if state.ID == "" {
				return invalidProjection()
			}
			followsChanged, followsPending, followsNextOpen, err := refreshFollowCounts(ctx, store, clock, heartbeat, state.ID, owner, now, phases)
			if err != nil {
				return err
			}
			previous := state.RustRefresh
			if !state.PayloadPresent || previous == nil {
				previous = nil
			}
			needsSource := state.RustPending || state.Error || followsChanged || previous == nil ||
				!sameDate(previous.DirtyAt, state.DirtyAt) ||
				(previous.NextSourceAt != nil && !previous.NextSourceAt.After(now)) ||
				(state.DirtyAt != nil && sameDate(state.NextRefreshAt, state.DirtyAt))
			var source *RefreshState
			if needsSource {
				result, err := sourceState(ctx, store, state.ID, now)
				if err != nil {
					return err
				}
				source = result
			} else {
				source = previous
			}
			var payload map[string]any
			if previous == nil || previous.Fingerprint != source.Fingerprint {
				var period7 map[string]any
				if err := timedPhase(phases, "period7Ms", func() error {
					var err error
					period7, err = store.AggregatePeriod(ctx, state.ID, 7, now)
					return err
				}); err != nil {
					return err
				}
				if err := timedPhase(phases, "reciprocityMs", func() error {
					return attachReciprocity(ctx, store, state.ID, period7, now)
				}); err != nil {
					return err
				}
				var period30 map[string]any
				if err := timedPhase(phases, "period30Ms", func() error {
					var err error
					period30, err = store.AggregatePeriod(ctx, state.ID, 30, now)
					return err
				}); err != nil {
					return err
				}
				if err := timedPhase(phases, "reciprocityMs", func() error {
					return attachReciprocity(ctx, store, state.ID, period30, now)
				}); err != nil {
					return err
				}
				candidate := map[string]any{
					"7":  periodPayload(7, now, period7),
					"30": periodPayload(30, now, period30),
				}
				if !state.PayloadPresent || !SameRaidPayload(state.Payload, candidate) {
					payload = candidate
				}
			}
			previousRepair := (*time.Time)(nil)
			if previous != nil {
				previousRepair = previous.NextRepairAt
			}
			var nextRepair *time.Time
			if source.HasFollowWindows {
				if previousRepair != nil && (previousRepair.After(now) || followsPending) {
					nextRepair = previousRepair
				} else {
					t := now.Add(time.Duration(RepairMs) * time.Millisecond)
					nextRepair = &t
				}
			}
			dirtyAt := state.DirtyAt
			refresh := RefreshState{
				Version:          1,
				Fingerprint:      source.Fingerprint,
				NextSourceAt:     source.NextSourceAt,
				NextRepairAt:     nextRepair,
				NextOpenAt:       followsNextOpen,
				DirtyAt:          dirtyAt,
				HasFollowWindows: source.HasFollowWindows,
			}
			next := RaidNextRefreshAt(refresh, followsPending, now)
			err = timedPhase(phases, "publishMs", func() error {
				if err := heartbeat.assertOwner(ctx, store, state.ID, owner, clock); err != nil {
					return err
				}
				values := map[string]any{
					"rustRefresh": refreshStateDocument(refresh),
					"error":       false,
					"rustPending": false,
				}
				if payload != nil {
					values["payload"] = payload
					values["updatedAt"] = now
				}
				if next != nil {
					values["nextRefreshAt"] = *next
				}
				saved, err := store.PublishSummary(ctx, state.ID, owner, state.DirtyAt, clockNow(clock), values, next == nil)
				if err != nil {
					return err
				}
				if !saved {
					return heartbeat.assertOwner(ctx, store, state.ID, owner, clock)
				}
				if payload != nil {
					published = 1
				}
				return nil
			})
			return err
		}()
		if innerErr != nil {
			failure = innerErr
			failed = true
			wall := clockNow(clock)
			_ = store.MarkSummaryError(ctx, state.ID, owner, state.DirtyAt, wall, wall.Add(30000*time.Millisecond))
		}
	}()
	releaseErr := timedPhase(phases, "releaseMs", func() error {
		heartbeat.stop()
		return store.ReleaseSummary(ctx, id, owner)
	})
	if releaseErr != nil {
		if !failed {
			failed = true
			failure = releaseErr
		}
	}
	if failed {
		if failure == nil {
			failure = errors.New("Raid analytics projection failed")
		}
		return ProjectionResult{}, &RaidProjectionError{Cause: failure, Durations: phases, Channels: channels}
	}
	return ProjectionResult{Channels: channels, Published: published, Phases: phases}, nil
}

func periodPayload(days int, now time.Time, period map[string]any) map[string]any {
	out := map[string]any{
		"days": days,
		"from": RaidRangeStart(days, now),
		"to":   now,
	}
	for k, v := range period {
		out[k] = v
	}
	return out
}

// ProjectRaidSummaryOnce ports projectRaidSummaryOnce(now).
func ProjectRaidSummaryOnce(ctx context.Context, store AnalyticsStore, now time.Time, clock Clock) (bool, error) {
	result, err := ProjectRaidSummaryOnceObserved(ctx, store, now, clock)
	if err != nil {
		return false, err
	}
	return result.Channels > 0, nil
}

func sourceState(ctx context.Context, store AnalyticsStore, channelID string, now time.Time) (*RefreshState, error) {
	fingerprint := CreateRaidSourceFingerprint(now)
	if err := store.ScanSourceRows(ctx, channelID, now, func(row bson.Raw) error {
		return fingerprint.Add(row)
	}); err != nil {
		return nil, err
	}
	hexDigest, nextSourceAt, hasFollowWindows := fingerprint.Finish()
	return &RefreshState{
		Version:          1,
		Fingerprint:      hexDigest,
		NextSourceAt:     nextSourceAt,
		HasFollowWindows: hasFollowWindows,
	}, nil
}

func attachReciprocity(ctx context.Context, store AnalyticsStore, channelID string, data map[string]any, now time.Time) error {
	incoming := doc.Array(data, "incoming")
	topIncoming := doc.Array(data, "topIncoming")
	seen := map[string]bool{}
	peers := make([]string, 0, len(incoming)+len(topIncoming))
	addPeer := func(peer string) {
		if peer == "" || seen[peer] {
			return
		}
		seen[peer] = true
		peers = append(peers, peer)
	}
	for _, item := range incoming {
		if m := doc.Map(item); m != nil {
			addPeer(doc.String(m, "peerID"))
		}
	}
	for _, item := range topIncoming {
		if m := doc.Map(item); m != nil {
			addPeer(doc.String(m, "_id"))
		}
	}
	lastSent, err := store.AggregateReciprocity(ctx, channelID, peers, now)
	if err != nil {
		return err
	}
	if lastSent == nil {
		lastSent = map[string]time.Time{}
	}
	newIncoming := make([]any, len(incoming))
	for i, item := range incoming {
		row := doc.Map(item)
		if row == nil {
			newIncoming[i] = item
			continue
		}
		copyRow := make(map[string]any, len(row)+1)
		for k, v := range row {
			copyRow[k] = v
		}
		if t, ok := lastSent[doc.String(row, "peerID")]; ok {
			copyRow["lastOutgoingAt"] = t
		} else {
			copyRow["lastOutgoingAt"] = nil
		}
		newIncoming[i] = copyRow
	}
	newTop := make([]any, len(topIncoming))
	for i, item := range topIncoming {
		row := doc.Map(item)
		if row == nil {
			newTop[i] = item
			continue
		}
		copyRow := make(map[string]any, len(row)+1)
		for k, v := range row {
			copyRow[k] = v
		}
		if t, ok := lastSent[doc.String(row, "_id")]; ok {
			copyRow["lastOutgoingAt"] = t
		} else {
			copyRow["lastOutgoingAt"] = nil
		}
		newTop[i] = copyRow
	}
	data["incoming"] = newIncoming
	data["topIncoming"] = newTop
	return nil
}

// RaidAnalyticsBacklogHealth ports raidAnalyticsBacklogHealth(now).
func RaidAnalyticsBacklogHealth(ctx context.Context, store AnalyticsStore, now time.Time) (BacklogHealth, error) {
	due, oldestPresent, oldest, err := store.BacklogHealth(ctx, now)
	if err != nil {
		return BacklogHealth{}, err
	}
	result := BacklogHealth{DueChannels: int64(math.Min(float64(due), MaxMetric))}
	if oldestPresent {
		age := now.UnixMilli() - oldest.UnixMilli()
		if age < 0 {
			age = 0
		}
		capped := int64(math.Min(float64(age), MaxMetric))
		result.OldestDueAgeMs = &capped
	}
	return result, nil
}

// ApplyRaidAnalyticsEventMap is an alias for callers holding a raw document
// map (bson.M is accepted directly by ApplyRaidAnalyticsEvent).
func ApplyRaidAnalyticsEventMap(ctx context.Context, env *platform.Env, event map[string]any) error {
	return ApplyRaidAnalyticsEvent(ctx, env, bson.M(event))
}
