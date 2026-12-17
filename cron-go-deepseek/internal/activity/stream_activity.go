package activity

import (
	"context"
	"math"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ChatFragment is one Twitch chat message fragment needed by emote extraction.
type ChatFragment struct {
	Text  string
	Type  string
	Emote *ChatFragmentEmote
}

// ChatFragmentEmote is the fragment emote identity.
type ChatFragmentEmote struct {
	ID string
}

// ChatMessage is the message shape accepted by ExtractTimelineEmotes.
type ChatMessage struct {
	Fragments []ChatFragment
}

// CaptureSession is the bounded session reference used when capturing
// metadata receipts.
type CaptureSession struct {
	ID        bson.ObjectID
	StartedAt time.Time
}

// CaptureInput is one stream activity metadata receipt.
type CaptureInput struct {
	ChannelID  string
	EventID    string
	Kind       string
	OccurredAt *time.Time
	Session    *CaptureSession
	Actor      string
	ActorLabel string
	Key        string
	Label      string
	Value      *float64
	Outcome    string
	Emotes     []ActivityEmote
}

// StreamActivityDoc is the exact stream_activities insert document.
type StreamActivityDoc struct {
	ID         string
	ChannelID  string
	SessionID  bson.ObjectID
	OccurredAt time.Time
	Offset     float64
	Kind       string
	Actor      string
	ActorLabel string
	Key        string
	Label      string
	Value      float64
	Outcome    string
	Emotes     []ActivityEmote
	ExpiresAt  time.Time
}

// StreamDistinctDoc is one bounded per-chatter bucket insert.
type StreamDistinctDoc struct {
	ID        string
	ChannelID string
	SessionID bson.ObjectID
	Actor     string
	Bucket    int64
	FirstSeq  int64
	ExpiresAt time.Time
}

// StreamAggregateOp is one fenced stream_activity_aggregates upsert.
type StreamAggregateOp struct {
	ID        string
	ChannelID string
	SessionID bson.ObjectID
	Scope     string
	Kind      string
	Key       string
	Actor     string
	Bucket    int64
	Label     string
	Inc       map[string]float64
	FirstAt   time.Time
	MessageAt *time.Time
	ExpiresAt time.Time
	Seq       int64
	UpdatedAt time.Time
}

// StreamProjectionState is the claimed stream_activity_states checkpoint.
type StreamProjectionState struct {
	ID        string
	Seq       int64
	ActiveSeq int64
	ActiveIDs []string
}

// StreamHealthState is the read-only checkpoint health view.
type StreamHealthState struct {
	Exists      bool
	Seq         *int64
	ActiveCount int64
}

// StreamAggregateRow is one decoded aggregate document.
type StreamAggregateRow struct {
	ID               string
	ChannelID        string
	SessionID        bson.ObjectID
	Scope            string
	Kind             string
	Key              string
	Actor            string
	Label            string
	Bucket           int64
	Count            float64
	Messages         float64
	Commands         float64
	Emotes           float64
	EmoteMessages    float64
	Chatters         float64
	Failures         float64
	Redemptions      float64
	Follows          float64
	Subs             float64
	Bits             float64
	Raids            float64
	FirstSeq         int64
	LastSeq          int64
	FirstAt          *time.Time
	MessageStartedAt *time.Time
	UpdatedAt        *time.Time
	ExpiresAt        time.Time
}

// StreamActivityStore is the persistence contract for stream activity capture,
// projection, checkpointing, health and bounded reads.
type StreamActivityStore interface {
	EnsureStreamState(ctx context.Context) error
	ClaimStreamState(ctx context.Context, owner string, now, leaseUntil time.Time) (*StreamProjectionState, error)
	RenewStreamLease(ctx context.Context, stateID, owner string, leaseUntil time.Time) (bool, error)
	StreamStateOwned(ctx context.Context, stateID, owner string, after time.Time) (bool, error)
	FindPendingStreamActivityIDs(ctx context.Context, now time.Time, limit int) ([]string, error)
	SaveStreamActive(ctx context.Context, stateID, owner string, seq int64, ids []string) (bool, error)
	FindStreamActivities(ctx context.Context, ids []string) ([]ActivityRow, error)
	BulkInsertDistinct(ctx context.Context, docs []StreamDistinctDoc) error
	FindDistinctInsertedIDs(ctx context.Context, ids []string, seq int64) ([]string, error)
	BulkUpsertStreamAggregates(ctx context.Context, ops []StreamAggregateOp) error
	MarkStreamActivitiesProcessed(ctx context.Context, ids []string) error
	CompleteStreamProjection(ctx context.Context, stateID, owner string, updatedAt time.Time) (bool, error)
	ReleaseStreamState(ctx context.Context, stateID, owner string, epoch time.Time) error
	OldestPendingActivity(ctx context.Context, now time.Time) (*time.Time, error)
	StreamStateForHealth(ctx context.Context) (*StreamHealthState, error)
	FindCaptureSession(ctx context.Context, channelID string, at time.Time) (*CaptureSession, error)
	InsertStreamActivity(ctx context.Context, doc StreamActivityDoc) error
	FindStreamSummaryAggregate(ctx context.Context, channelID string, sessionID bson.ObjectID, now time.Time) (*StreamAggregateRow, error)
	FindStreamRankAggregates(ctx context.Context, channelID string, sessionID bson.ObjectID, kind string, now time.Time, limit int64) ([]StreamAggregateRow, error)
	FindStreamChartAggregates(ctx context.Context, channelID string, sessionID bson.ObjectID, now time.Time) ([]StreamAggregateRow, error)
	StreamActivityPendingExists(ctx context.Context, channelID string, sessionID bson.ObjectID, now time.Time) (bool, error)
}

// ExtractTimelineEmotes extracts Twitch-native emote counts from the first 500
// chat fragments, preserving first-seen order and bounded labels.
func ExtractTimelineEmotes(message ChatMessage) []ActivityEmote {
	rows := make([]ActivityEmote, 0)
	index := make(map[string]int)
	fragments := message.Fragments
	if len(fragments) > 500 {
		fragments = fragments[:500]
	}
	for _, fragment := range fragments {
		if fragment.Type != "emote" || fragment.Emote == nil || fragment.Emote.ID == "" {
			continue
		}
		key := "twitch:" + Bounded(fragment.Emote.ID, 64)
		idx, exists := index[key]
		if !exists {
			idx = len(rows)
			index[key] = idx
			rows = append(rows, ActivityEmote{Key: key, Label: Bounded(fragment.Text, 64), Count: 0})
		}
		rows[idx].Count++
	}
	return rows
}

// CaptureStreamActivity records one idempotent metadata receipt. Missing
// event/channel IDs, out-of-retention timestamps and sessions not covering the
// event are silently ignored like the TS collector.
func CaptureStreamActivity(ctx context.Context, store StreamActivityStore, clock Clock, input CaptureInput) error {
	if input.EventID == "" || input.ChannelID == "" {
		return nil
	}
	now := Now(clock).UTC()
	nowMs := now.UnixMilli()
	at := now
	atMs := nowMs
	if input.OccurredAt != nil {
		at = input.OccurredAt.UTC()
		atMs = at.UnixMilli()
	}
	if atMs < nowMs-RetentionMs || atMs > nowMs+60_000 {
		return nil
	}
	session := input.Session
	if session == nil {
		found, err := store.FindCaptureSession(ctx, input.ChannelID, at)
		if err != nil {
			return err
		}
		if found == nil {
			return nil
		}
		session = found
	}
	if atMs < session.StartedAt.UnixMilli() {
		return nil
	}
	value := 1.0
	if input.Value != nil {
		value = *input.Value
	}
	value = math.Max(0, value)
	outcome := "ok"
	if input.Outcome == "error" {
		outcome = "error"
	}
	emotes := input.Emotes
	if emotes == nil {
		emotes = make([]ActivityEmote, 0)
	}
	occurred := time.UnixMilli(atMs).UTC()
	expires := time.UnixMilli(atMs + RetentionMs).UTC()
	docValue := StreamActivityDoc{
		ID:         HashParts(input.ChannelID, input.Kind, input.EventID),
		ChannelID:  input.ChannelID,
		SessionID:  session.ID,
		OccurredAt: occurred,
		Offset:     float64(atMs-session.StartedAt.UnixMilli()) / 1000,
		Kind:       input.Kind,
		Actor:      Bounded(input.Actor, 64),
		ActorLabel: Bounded(input.ActorLabel, 64),
		Key:        Bounded(input.Key, 100),
		Label:      Bounded(input.Label, 100),
		Value:      value,
		Outcome:    outcome,
		Emotes:     emotes,
		ExpiresAt:  expires,
	}
	if err := store.InsertStreamActivity(ctx, docValue); err != nil {
		if HasErrorCode(err, 11000) {
			return nil
		}
		return err
	}
	return nil
}

type streamChange struct {
	ID        string
	ChannelID string
	SessionID bson.ObjectID
	Scope     string
	Kind      string
	Key       string
	Actor     string
	Bucket    int64
	Label     string
	Inc       map[string]float64
	FirstAt   time.Time
	MessageAt *time.Time
	ExpiresAt time.Time
}

func streamBucket(offset float64) int64 {
	if math.IsNaN(offset) || offset == 0 {
		offset = 0
	}
	return int64(math.Floor(offset / 300))
}

func emoteMetricCount(count float64) float64 {
	if math.IsNaN(count) {
		return 0
	}
	return count
}

// ProjectStreamActivityBatch projects one fenced batch of metadata receipts into
// scalar aggregate rows with a persisted, replay-safe batch sequence.
func ProjectStreamActivityBatch(ctx context.Context, store StreamActivityStore, clock Clock, limit int, newOwner func() string) (int, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > StreamBatchMax {
		limit = StreamBatchMax
	}
	owner := ""
	if newOwner != nil {
		owner = newOwner()
	}
	if owner == "" {
		owner = NewUUID()
	}
	now := Now(clock).UTC()
	if err := store.EnsureStreamState(ctx); err != nil {
		return 0, err
	}
	state, err := store.ClaimStreamState(ctx, owner, now, Now(clock).UTC().Add(StreamActivityLease))
	if err != nil {
		return 0, err
	}
	if state == nil {
		return 0, nil
	}
	stateID := state.ID
	if stateID == "" {
		stateID = StreamStateID
	}

	heartbeat := StartLeaseHeartbeat(ctx, clock, LeaseHeartbeatInterval, func(renewCtx context.Context) (bool, error) {
		return store.RenewStreamLease(renewCtx, stateID, owner, Now(clock).UTC().Add(StreamActivityLease))
	})

	result, runErr := func() (int, error) {
		active := state.ActiveIDs
		activeSeq := state.ActiveSeq
		if len(active) == 0 {
			pending, err := store.FindPendingStreamActivityIDs(ctx, now, limit)
			if err != nil {
				return 0, err
			}
			if len(pending) == 0 {
				return 0, nil
			}
			activeSeq = state.Seq + 1
			saved, err := store.SaveStreamActive(ctx, stateID, owner, activeSeq, pending)
			if err != nil {
				return 0, err
			}
			if !saved {
				return 0, ErrStreamActivityLeaseLost
			}
			active = pending
		}
		seq := activeSeq
		ids := active
		rows, err := store.FindStreamActivities(ctx, ids)
		if err != nil {
			return 0, err
		}

		changes := make([]*streamChange, 0)
		index := make(map[string]int)
		lookup := func(id string) *streamChange {
			idx, ok := index[id]
			if !ok {
				return nil
			}
			return changes[idx]
		}
		add := func(row ActivityRow, scope, kind, key, actor string, bucket int64, inc map[string]float64, label string) {
			id := HashParts(row.ChannelID, row.SessionID.Hex(), scope, kind, key, actor, bucket)
			item := lookup(id)
			if item == nil {
				item = &streamChange{
					ID:        id,
					ChannelID: row.ChannelID,
					SessionID: row.SessionID,
					Scope:     scope,
					Kind:      kind,
					Key:       key,
					Actor:     actor,
					Bucket:    bucket,
					Label:     label,
					Inc:       make(map[string]float64),
					FirstAt:   row.OccurredAt,
					ExpiresAt: row.ExpiresAt,
				}
				index[id] = len(changes)
				changes = append(changes, item)
			}
			for name, value := range inc {
				item.Inc[name] += value
			}
			if row.OccurredAt.Before(item.FirstAt) {
				item.FirstAt = row.OccurredAt
			}
			if row.Kind == "message" && (item.MessageAt == nil || row.OccurredAt.Before(*item.MessageAt)) {
				value := row.OccurredAt
				item.MessageAt = &value
			}
			if row.ExpiresAt.After(item.ExpiresAt) {
				item.ExpiresAt = row.ExpiresAt
			}
		}

		type distinctItem struct {
			ID     string
			Row    ActivityRow
			Bucket int64
		}
		distinct := make([]distinctItem, 0)
		distinctIndex := make(map[string]int)
		for _, row := range rows {
			if row.Kind != "message" || row.Actor == "" || row.Actor == BotAccountID {
				continue
			}
			bucket := streamBucket(row.Offset)
			id := HashParts(row.ChannelID, row.SessionID.Hex(), "distinct", row.Actor, bucket)
			if idx, exists := distinctIndex[id]; exists {
				distinct[idx].Row = row
				distinct[idx].Bucket = bucket
			} else {
				distinctIndex[id] = len(distinct)
				distinct = append(distinct, distinctItem{ID: id, Row: row, Bucket: bucket})
			}
		}

		assertOwner := func() error {
			if heartbeat.Lost() {
				return ErrStreamActivityLeaseLost
			}
			owned, err := store.StreamStateOwned(ctx, stateID, owner, Now(clock).UTC())
			if err != nil {
				return err
			}
			if !owned || heartbeat.Lost() {
				return ErrStreamActivityLeaseLost
			}
			return nil
		}

		if len(distinct) > 0 {
			if err := assertOwner(); err != nil {
				return 0, err
			}
			docs := make([]StreamDistinctDoc, 0, len(distinct))
			distinctIDs := make([]string, 0, len(distinct))
			for _, item := range distinct {
				docs = append(docs, StreamDistinctDoc{
					ID:        item.ID,
					ChannelID: item.Row.ChannelID,
					SessionID: item.Row.SessionID,
					Actor:     item.Row.Actor,
					Bucket:    item.Bucket,
					FirstSeq:  seq,
					ExpiresAt: item.Row.ExpiresAt,
				})
				distinctIDs = append(distinctIDs, item.ID)
			}
			if err := store.BulkInsertDistinct(ctx, docs); err != nil {
				return 0, err
			}
			inserted, err := store.FindDistinctInsertedIDs(ctx, distinctIDs, seq)
			if err != nil {
				return 0, err
			}
			for _, id := range inserted {
				if idx, ok := distinctIndex[id]; ok {
					item := distinct[idx]
					add(item.Row, "chart", "", "", "", item.Bucket, map[string]float64{"chatters": 1}, "")
				}
			}
		}

		for _, row := range rows {
			bucket := streamBucket(row.Offset)
			quantity := 1.0
			if row.HasValue {
				quantity = row.Value
			}
			metric := make(map[string]float64)
			switch row.Kind {
			case "message":
				metric["messages"] = 1
				emotesTotal := 0.0
				for _, emote := range row.Emotes {
					emotesTotal += emoteMetricCount(emote.Count)
				}
				metric["emotes"] = emotesTotal
				if len(row.Emotes) > 0 {
					metric["emoteMessages"] = 1
				} else {
					metric["emoteMessages"] = 0
				}
				for _, emote := range row.Emotes {
					count := emoteMetricCount(emote.Count)
					add(row, "rank", "emote", emote.Key, "", -1, map[string]float64{"count": count, "messages": 1}, emote.Label)
					if row.Actor != "" {
						actorLabel := row.ActorLabel
						if actorLabel == "" {
							actorLabel = row.Actor
						}
						add(row, "actor", "emote", emote.Key, row.Actor, -1, map[string]float64{"count": count, "messages": 1}, actorLabel)
					}
				}
			case "command":
				metric["commands"] = 1
				failures := 0.0
				if row.Outcome == "error" {
					failures = 1
				}
				label := row.Label
				if label == "" {
					label = row.Key
				}
				add(row, "rank", "command", row.Key, "", -1, map[string]float64{"count": 1, "failures": failures}, label)
				if row.Actor != "" {
					actorLabel := row.ActorLabel
					if actorLabel == "" {
						actorLabel = row.Actor
					}
					add(row, "actor", "command", row.Key, row.Actor, -1, map[string]float64{"count": 1, "failures": failures}, actorLabel)
				}
			default:
				names := map[string]string{
					"redemption": "redemptions",
					"follow":     "follows",
					"sub":        "subs",
					"gift":       "subs",
					"bits":       "bits",
					"raid":       "raids",
				}
				if name, ok := names[row.Kind]; ok {
					if row.Kind == "raid" {
						metric[name] = 1
					} else {
						metric[name] = quantity
					}
				}
			}
			add(row, "chart", "", "", "", bucket, metric, "")
			add(row, "summary", "", "", "", -1, metric, "")
		}

		if err := assertOwner(); err != nil {
			return 0, err
		}
		if len(changes) > 0 {
			ops := make([]StreamAggregateOp, 0, len(changes))
			for _, item := range changes {
				ops = append(ops, StreamAggregateOp{
					ID:        item.ID,
					ChannelID: item.ChannelID,
					SessionID: item.SessionID,
					Scope:     item.Scope,
					Kind:      item.Kind,
					Key:       item.Key,
					Actor:     item.Actor,
					Bucket:    item.Bucket,
					Label:     item.Label,
					Inc:       item.Inc,
					FirstAt:   item.FirstAt,
					MessageAt: item.MessageAt,
					ExpiresAt: item.ExpiresAt,
					Seq:       seq,
					UpdatedAt: Now(clock).UTC(),
				})
			}
			if err := store.BulkUpsertStreamAggregates(ctx, ops); err != nil && !IsOnlyDuplicateKeyWriteErrors(err) {
				return 0, err
			}
		}

		if err := assertOwner(); err != nil {
			return 0, err
		}
		if err := store.MarkStreamActivitiesProcessed(ctx, ids); err != nil {
			return 0, err
		}
		completed, err := store.CompleteStreamProjection(ctx, stateID, owner, Now(clock).UTC())
		if err != nil {
			return 0, err
		}
		if !completed {
			return 0, ErrStreamActivityLeaseLost
		}
		return len(rows), nil
	}()

	heartbeat.Stop()
	cleanupCtx, cancel := CleanupContext(ctx)
	_ = store.ReleaseStreamState(cleanupCtx, stateID, owner, Epoch())
	cancel()
	return result, runErr
}

// StreamActivityHealth ports streamActivityHealth's bounded two-query probe.
func StreamActivityHealth(ctx context.Context, store StreamActivityStore, clock Clock) (map[string]any, error) {
	now := Now(clock).UTC()
	oldest, err := store.OldestPendingActivity(ctx, now)
	if err != nil {
		return nil, err
	}
	state, err := store.StreamStateForHealth(ctx)
	if err != nil {
		return nil, err
	}
	pendingWork := oldest != nil
	var oldestAge any
	if oldest != nil {
		age := now.UnixMilli() - oldest.UnixMilli()
		if age < 0 {
			age = 0
		}
		oldestAge = age
	}
	var checkpoint any
	var activeBatch any
	if state != nil && state.Exists {
		if state.Seq != nil {
			checkpoint = *state.Seq
		}
		activeBatch = state.ActiveCount
	}
	return map[string]any{
		"pending_work":          pendingWork,
		"oldest_pending_age_ms": oldestAge,
		"checkpoint_seq":        checkpoint,
		"active_batch_events":   activeBatch,
	}, nil
}

// GetStreamActivity builds the bounded timeline activity view for one session,
// hiding free-tier fields and returning the same capability flags as the TS
// helper.
func GetStreamActivity(ctx context.Context, store StreamActivityStore, clock Clock, channelID string, sessionID bson.ObjectID, tier string) (map[string]any, error) {
	now := Now(clock).UTC()
	summary, err := store.FindStreamSummaryAggregate(ctx, channelID, sessionID, now)
	if err != nil {
		return nil, err
	}
	commands, err := store.FindStreamRankAggregates(ctx, channelID, sessionID, "command", now, 20)
	if err != nil {
		return nil, err
	}
	emotes, err := store.FindStreamRankAggregates(ctx, channelID, sessionID, "emote", now, 20)
	if err != nil {
		return nil, err
	}
	series, err := store.FindStreamChartAggregates(ctx, channelID, sessionID, now)
	if err != nil {
		return nil, err
	}
	pending, err := store.StreamActivityPendingExists(ctx, channelID, sessionID, now)
	if err != nil {
		return nil, err
	}

	var totals any
	if summary != nil {
		totals = map[string]any{
			"messages":      summary.Messages,
			"commands":      summary.Commands,
			"emotes":        summary.Emotes,
			"emoteMessages": summary.EmoteMessages,
			"redemptions":   summary.Redemptions,
			"follows":       summary.Follows,
			"subs":          summary.Subs,
			"bits":          summary.Bits,
			"raids":         summary.Raids,
		}
	}
	commandItems := make([]any, 0, len(commands))
	for _, row := range commands {
		item := map[string]any{
			"key":   row.Key,
			"label": row.Label,
			"count": row.Count,
		}
		if tier != "free" {
			item["errors"] = row.Failures
		}
		commandItems = append(commandItems, item)
	}
	emoteItems := make([]any, 0, len(emotes))
	for _, row := range emotes {
		emoteItems = append(emoteItems, map[string]any{
			"key":      row.Key,
			"label":    row.Label,
			"count":    row.Count,
			"messages": row.Messages,
		})
	}
	truncated := len(series) > 2000
	if len(series) > 2000 {
		series = series[:2000]
	}
	seriesItems := make([]any, 0, len(series))
	for _, row := range series {
		item := map[string]any{
			"offsetSeconds": float64(row.Bucket * 300),
			"messages":      row.Messages,
			"chatters":      row.Chatters,
		}
		if tier != "free" {
			item["commands"] = row.Commands
			item["emotes"] = row.Emotes
		}
		seriesItems = append(seriesItems, item)
	}

	var coverageStartedAt any
	var chatterStartedAt any
	var updatedAt any
	if summary != nil {
		if summary.FirstAt != nil {
			coverageStartedAt = *summary.FirstAt
		}
		if summary.MessageStartedAt != nil {
			chatterStartedAt = *summary.MessageStartedAt
		}
		if summary.UpdatedAt != nil {
			updatedAt = *summary.UpdatedAt
		}
	}

	return map[string]any{
		"totals":            totals,
		"commands":          commandItems,
		"emotes":            emoteItems,
		"series":            seriesItems,
		"coverageStartedAt": coverageStartedAt,
		"chatterStartedAt":  chatterStartedAt,
		"updatedAt":         updatedAt,
		"pending":           pending,
		"truncated":         truncated,
		"planTier":          tier,
		"capabilities": map[string]any{
			"trends":     tier != "free",
			"comparison": tier != "free",
			"users":      tier == "pro",
		},
	}, nil
}
