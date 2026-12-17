package roulette

import (
	"context"
	"errors"
	"math"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

// Clock is the narrow time dependency used for Mongo millisecond deadlines.
type Clock interface {
	Now() time.Time
}

func clockNowMillis(clock Clock) int64 {
	if clock != nil {
		return clock.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

func validateChannel(channelID string) error {
	trimmed := wire.TrimSpace(channelID)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > 100 {
		return newRouletteError("invalid", "channel must contain 1–100 characters", 400)
	}
	return nil
}

func loadChannel(ctx context.Context, store Store, channelID string) (*ChannelRecord, error) {
	if err := validateChannel(channelID); err != nil {
		return nil, err
	}
	record, err := store.FindChannel(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if record != nil {
		return record, nil
	}
	err = store.InsertChannel(ctx, channelID, DefaultChannelDocument(channelID))
	if err != nil && !errors.Is(err, ErrDuplicateChannel) {
		return nil, err
	}
	record, err = store.FindChannel(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, errors.New("roulette: channel document unavailable")
	}
	return record, nil
}

// SettledResult is the outcome of one settled channel read/CAS attempt.
type SettledResult struct {
	Doc      *ChannelRecord
	Revision int64
	Changed  bool
	Now      int64
}

func settled(ctx context.Context, store Store, clock Clock, channelID string) (*SettledResult, error) {
	for attempt := 0; attempt < 20; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		record, err := loadChannel(ctx, store, channelID)
		if err != nil {
			return nil, err
		}
		if record.State == nil {
			return nil, errors.New("roulette: channel state unavailable")
		}
		now := clockNowMillis(clock)
		if !Settle(record.State, now) {
			return &SettledResult{Doc: record, Revision: record.Revision, Changed: false, Now: now}, nil
		}
		dueAt := DueAtForState(record.State)
		saved, err := store.UpdateSettled(ctx, channelID, record.Revision, record.State, dueAt)
		if err != nil {
			return nil, err
		}
		if saved {
			return &SettledResult{Doc: record, Revision: record.Revision + 1, Changed: true, Now: now}, nil
		}
	}
	return nil, newRouletteError("busy", "Roulette is busy", 409)
}

// ActionRun is the per-action status projection of snapshot().
type ActionRun struct {
	DrawID string `bson:"drawId" json:"drawId"`
	Status string `bson:"status" json:"status"`
}

func actionRuns(actions bson.A) []ActionRun {
	start := 0
	if len(actions) > 100 {
		start = len(actions) - 100
	}
	runs := make([]ActionRun, 0, len(actions)-start)
	for _, rawAction := range actions[start:] {
		action := doc.Map(rawAction)
		runs = append(runs, ActionRun{
			DrawID: doc.String(action, "drawId"),
			Status: doc.String(action, "status"),
		})
	}
	return runs
}

// Snapshot mirrors snapshot(channelId): it settles the durable deadline with a
// CAS and returns the state fields plus the last 100 action statuses.
func Snapshot(ctx context.Context, store Store, clock Clock, channelID string) (map[string]any, error) {
	if store == nil {
		return nil, errors.New("roulette: store is not configured")
	}
	result, err := settled(ctx, store, clock, channelID)
	if err != nil {
		return nil, err
	}
	serverTime := clockNowMillis(clock)
	out := make(map[string]any, len(result.Doc.State)+3)
	out["revision"] = result.Revision
	out["serverTime"] = serverTime
	for key, value := range result.Doc.State {
		out[key] = value
	}
	out["actionRuns"] = actionRuns(result.Doc.Actions)
	return out, nil
}

// SettleDueResult is one bounded completion pass over due channels.
type SettleDueResult struct {
	Changed int
	Fetched int
	Ready   bool
}

func blockedByStaleDeadline(record *ChannelRecord, now int64) bool {
	if record == nil || !record.HasDueAt || record.DueAt == nil {
		return false
	}
	dueAt, valid := jsToNumber(record.DueAt)
	if !valid || math.IsNaN(dueAt) {
		return false
	}
	return dueAt <= float64(now)
}

// SettleDue mirrors settleDue(): fetch at most 100 due channels, settle each
// with one CAS, and report ready when another due deadline is immediately
// available and no stale deadline blocked this pass.
func SettleDue(ctx context.Context, store Store, clock Clock) (SettleDueResult, error) {
	if store == nil {
		return SettleDueResult{}, errors.New("roulette: store is not configured")
	}
	if err := ctx.Err(); err != nil {
		return SettleDueResult{}, err
	}
	rows, err := store.FindDueChannelIDs(ctx, clockNowMillis(clock), 100)
	if err != nil {
		return SettleDueResult{}, err
	}
	changed := 0
	blocked := false
	for _, channelID := range rows {
		if err := ctx.Err(); err != nil {
			return SettleDueResult{}, err
		}
		result, err := settled(ctx, store, clock, channelID)
		if err != nil {
			return SettleDueResult{}, err
		}
		if result.Changed {
			changed++
		} else if blockedByStaleDeadline(result.Doc, result.Now) {
			blocked = true
		}
	}
	ready := false
	if len(rows) > 0 && !blocked {
		exists, err := store.DueChannelExists(ctx, clockNowMillis(clock))
		if err != nil {
			return SettleDueResult{}, err
		}
		ready = exists
	}
	return SettleDueResult{Changed: changed, Fetched: len(rows), Ready: ready}, nil
}
