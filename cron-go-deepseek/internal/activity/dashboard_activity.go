package activity

import (
	"context"
	"regexp"
	"time"
)

// DashboardActivityStore is the persistence contract for daily projection and
// readiness checks.
type DashboardActivityStore interface {
	EnsureDashboardState(ctx context.Context) error
	ClaimDashboardState(ctx context.Context, owner string, now, leaseUntil time.Time) (*DashboardProjectionState, error)
	RenewDashboardLease(ctx context.Context, owner string, leaseUntil time.Time) (bool, error)
	DashboardStateOwned(ctx context.Context, owner string, after time.Time) (bool, error)
	FindPendingDashboardActivityIDs(ctx context.Context, now time.Time, limit int) ([]string, error)
	SaveDashboardActive(ctx context.Context, owner string, seq int64, ids []string) (bool, error)
	FindDashboardActivities(ctx context.Context, ids []string, now time.Time) ([]ActivityRow, error)
	BulkUpsertDashboardDaily(ctx context.Context, changes []DailyChange) error
	UpsertDashboardSummaryQueue(ctx context.Context, channelID string, now time.Time) error
	UpdateDashboardSummaryQueue(ctx context.Context, channelID string, now time.Time) error
	MarkDashboardActivitiesProcessed(ctx context.Context, ids []string) error
	CompleteDashboardState(ctx context.Context, owner string, updatedAt time.Time) (bool, error)
	ReleaseDashboardState(ctx context.Context, owner string, epoch time.Time) error
	GetDashboardStateSnapshot(ctx context.Context) (DashboardStateSnapshot, error)
	DashboardPendingExists(ctx context.Context, now time.Time) (bool, error)
	DashboardSummaryDue(ctx context.Context, now time.Time) (bool, error)
}

// DashboardProjectionState is the claimed dashboard-daily-v1 checkpoint.
type DashboardProjectionState struct {
	Seq       int64
	ActiveSeq int64
	ActiveIDs []string
	HasActive bool
}

// DashboardStateSnapshot is the selected readiness view of dashboard-daily-v1.
type DashboardStateSnapshot struct {
	Exists     bool
	LeaseUntil *time.Time
	ActiveIDs  []string
}

// DailyChange is one fenced dashboard_activity_daily upsert.
type DailyChange struct {
	ID        string
	ChannelID string
	Day       time.Time
	Kind      string
	Key       string
	Label     string
	Count     float64
	FirstAt   time.Time
	ExpiresAt time.Time
	Seq       int64
}

// RankItem is one aggregated command/emote rank row.
type RankItem struct {
	Key   string
	Label string
	Count float64
}

// KindTotal is one facet totals row for a daily kind.
type KindTotal struct {
	Kind     string
	Count    float64
	Distinct float64
	FirstAt  *time.Time
}

// PeriodData is the facet result used to build an activity summary period.
type PeriodData struct {
	Commands       []RankItem
	Emotes         []RankItem
	StreamerEmotes []RankItem
	StreamerTotal  float64
	Totals         []KindTotal
}

// SummaryClaim is the claimed dashboard activity summary channel.
type SummaryClaim struct {
	ChannelID string
}

// DashboardSummaryStore is the persistence contract for summary refreshes.
type DashboardSummaryStore interface {
	ClaimDashboardSummary(ctx context.Context, owner string, now, leaseUntil time.Time) (*SummaryClaim, error)
	PublishDashboardSummary(ctx context.Context, channelID, owner string, ownedAfter time.Time, payload map[string]any, updatedAt time.Time) (bool, error)
	RescheduleDashboardSummary(ctx context.Context, channelID, owner string, ownedAfter, dirtyAtLTE, nextRefreshAt time.Time) error
	FailDashboardSummary(ctx context.Context, channelID, owner string, ownedAfter, nextRefreshAt time.Time) error
	ReleaseDashboardSummary(ctx context.Context, channelID, owner string, epoch time.Time) error
	DashboardDailyPeriod(ctx context.Context, channelID string, from, to, now time.Time, emoteKeys []string) (PeriodData, error)
	DashboardPendingInRange(ctx context.Context, channelID string, from, to, now time.Time) (bool, error)
}

// ChannelEmote is one Twitch channel emote entry.
type ChannelEmote struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ChannelEmoteCatalog is the shared channel catalog view.
type ChannelEmoteCatalog struct {
	Emotes    []ChannelEmote
	Status    string
	CheckedAt *string
}

// EmoteCatalog supplies the channel emote catalog to summary builds.
type EmoteCatalog interface {
	Get(ctx context.Context, channelID string) (ChannelEmoteCatalog, error)
}

// UnavailableEmoteCatalog is the catalog used when the provider cannot answer.
func UnavailableEmoteCatalog() ChannelEmoteCatalog {
	return ChannelEmoteCatalog{Emotes: []ChannelEmote{}, Status: "unavailable", CheckedAt: nil}
}

var dashboardEmoteKeyPattern = regexp.MustCompile(`^twitch:[a-zA-Z0-9_-]{1,64}$`)

// DashboardDayStart returns UTC midnight for at, matching dashboardDayStart.
func DashboardDayStart(at time.Time) time.Time {
	utc := at.UTC()
	return time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
}

// DashboardRangeStart returns the first UTC day in a rolling inclusive range.
func DashboardRangeStart(days int, now time.Time) time.Time {
	return DashboardDayStart(now).Add(-time.Duration(days-1) * 24 * time.Hour)
}

// QueueDashboardActivity marks a channel summary dirty and due immediately.
func QueueDashboardActivity(ctx context.Context, store DashboardActivityStore, channelID string, now time.Time) error {
	now = now.UTC()
	if err := store.UpsertDashboardSummaryQueue(ctx, channelID, now); err != nil {
		if !HasErrorCode(err, 11000) {
			return err
		}
		return store.UpdateDashboardSummaryQueue(ctx, channelID, now)
	}
	return nil
}

// ProjectDashboardActivityBatch projects one fenced batch of retained
// command/message metadata into UTC-day scalar rows.
func ProjectDashboardActivityBatch(ctx context.Context, store DashboardActivityStore, clock Clock, limit int, newOwner func() string) (int, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > DashboardBatchMax {
		limit = DashboardBatchMax
	}
	owner := ""
	if newOwner != nil {
		owner = newOwner()
	}
	if owner == "" {
		owner = NewUUID()
	}
	now := Now(clock).UTC()

	if err := store.EnsureDashboardState(ctx); err != nil {
		return 0, err
	}
	state, err := store.ClaimDashboardState(ctx, owner, now, now.Add(DashboardActivityLease))
	if err != nil {
		return 0, err
	}
	if state == nil {
		return 0, nil
	}

	heartbeat := StartLeaseHeartbeat(ctx, clock, LeaseHeartbeatInterval, func(renewCtx context.Context) (bool, error) {
		return store.RenewDashboardLease(renewCtx, owner, Now(clock).UTC().Add(DashboardActivityLease))
	})

	result, runErr := func() (int, error) {
		active := state.ActiveIDs
		activeSeq := state.ActiveSeq
		if len(active) == 0 {
			pending, err := store.FindPendingDashboardActivityIDs(ctx, now, limit)
			if err != nil {
				return 0, err
			}
			if len(pending) == 0 {
				return 0, nil
			}
			activeSeq = state.Seq + 1
			saved, err := store.SaveDashboardActive(ctx, owner, activeSeq, pending)
			if err != nil {
				return 0, err
			}
			if !saved {
				return 0, ErrDashboardActivityLeaseLost
			}
			active = pending
		}

		rows, err := store.FindDashboardActivities(ctx, active, now)
		if err != nil {
			return 0, err
		}

		changes := make([]DailyChange, 0)
		index := make(map[string]int)
		add := func(row ActivityRow, kind, key, label string, count float64) {
			if _, ok := SafePositiveInteger(count); !ok {
				return
			}
			day := DashboardDayStart(row.OccurredAt)
			id := HashParts(row.ChannelID, JSISOString(day), kind, key)
			idx, exists := index[id]
			if !exists {
				idx = len(changes)
				index[id] = idx
				changes = append(changes, DailyChange{
					ID:        id,
					ChannelID: row.ChannelID,
					Day:       day,
					Kind:      kind,
					Key:       key,
					Label:     label,
					Count:     0,
					FirstAt:   row.OccurredAt,
					ExpiresAt: row.ExpiresAt,
					Seq:       activeSeq,
				})
			}
			change := &changes[idx]
			change.Count += count
			if row.OccurredAt.Before(change.FirstAt) {
				change.FirstAt = row.OccurredAt
			}
			if row.ExpiresAt.After(change.ExpiresAt) {
				change.ExpiresAt = row.ExpiresAt
			}
		}

		for _, row := range rows {
			add(row, "coverage", "", "", 1)
			if row.Kind == "command" {
				key := Bounded(row.Key, 100)
				labelSource := row.Label
				if labelSource == "" {
					labelSource = row.Key
				}
				add(row, "command", key, Bounded(labelSource, 100), 1)
				continue
			}
			for _, emote := range row.Emotes {
				if !dashboardEmoteKeyPattern.MatchString(emote.Key) {
					continue
				}
				add(row, "emote", emote.Key, Bounded(emote.Label, 64), emote.Count)
			}
		}

		assertOwner := func() error {
			if heartbeat.Lost() {
				return ErrDashboardActivityLeaseLost
			}
			owned, err := store.DashboardStateOwned(ctx, owner, Now(clock).UTC())
			if err != nil {
				return err
			}
			if !owned || heartbeat.Lost() {
				return ErrDashboardActivityLeaseLost
			}
			return nil
		}

		if err := assertOwner(); err != nil {
			return 0, err
		}
		if len(changes) > 0 {
			if err := store.BulkUpsertDashboardDaily(ctx, changes); err != nil && !IsOnlyDuplicateKeyWriteErrors(err) {
				return 0, err
			}
		}
		if err := assertOwner(); err != nil {
			return 0, err
		}

		seenChannels := make(map[string]struct{})
		for _, row := range rows {
			if _, ok := seenChannels[row.ChannelID]; ok {
				continue
			}
			seenChannels[row.ChannelID] = struct{}{}
			if err := QueueDashboardActivity(ctx, store, row.ChannelID, Now(clock).UTC()); err != nil {
				return 0, err
			}
		}

		if err := assertOwner(); err != nil {
			return 0, err
		}
		if err := store.MarkDashboardActivitiesProcessed(ctx, active); err != nil {
			return 0, err
		}
		completed, err := store.CompleteDashboardState(ctx, owner, Now(clock).UTC())
		if err != nil {
			return 0, err
		}
		if !completed {
			return 0, ErrDashboardActivityLeaseLost
		}
		return len(rows), nil
	}()

	heartbeat.Stop()
	cleanupCtx, cancel := CleanupContext(ctx)
	_ = store.ReleaseDashboardState(cleanupCtx, owner, Epoch())
	cancel()
	return result, runErr
}

// DashboardActivityReady reports whether the projector or a channel summary
// has due work right now, never inferring readiness from event counts.
func DashboardActivityReady(ctx context.Context, store DashboardActivityStore, now time.Time) (bool, error) {
	now = now.UTC()
	snapshot, err := store.GetDashboardStateSnapshot(ctx)
	if err != nil {
		return false, err
	}
	leaseAvailable := !snapshot.Exists || (snapshot.LeaseUntil != nil && !snapshot.LeaseUntil.After(now))
	if leaseAvailable {
		if len(snapshot.ActiveIDs) > 0 {
			return true, nil
		}
		pending, err := store.DashboardPendingExists(ctx, now)
		if err != nil {
			return false, err
		}
		if pending {
			return true, nil
		}
	}
	return store.DashboardSummaryDue(ctx, now)
}

// BoundedEmoteCatalog races the catalog lookup against the 10 s catalog limit
// and returns unavailable on timeout, failure or cancellation.
func BoundedEmoteCatalog(ctx context.Context, catalog EmoteCatalog, clock Clock, channelID string) ChannelEmoteCatalog {
	unavailable := UnavailableEmoteCatalog()
	if catalog == nil {
		return unavailable
	}
	catalogCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		catalog ChannelEmoteCatalog
		err     error
	}
	done := make(chan result, 1)
	go func() {
		value, err := catalog.Get(catalogCtx, channelID)
		done <- result{catalog: value, err: err}
	}()
	select {
	case res := <-done:
		if res.err != nil {
			return unavailable
		}
		if res.catalog.Emotes == nil {
			res.catalog.Emotes = []ChannelEmote{}
		}
		return res.catalog
	case <-After(clock, 10*time.Second):
		cancel()
		return unavailable
	case <-ctx.Done():
		cancel()
		return unavailable
	}
}

func buildDashboardPeriod(ctx context.Context, store DashboardSummaryStore, channelID string, days int, now time.Time, catalog ChannelEmoteCatalog) (map[string]any, error) {
	from := DashboardRangeStart(days, now)
	emoteKeys := make([]string, 0, len(catalog.Emotes))
	for _, emote := range catalog.Emotes {
		emoteKeys = append(emoteKeys, "twitch:"+emote.ID)
	}
	data, err := store.DashboardDailyPeriod(ctx, channelID, from, now, now, emoteKeys)
	if err != nil {
		return nil, err
	}
	pending, err := store.DashboardPendingInRange(ctx, channelID, from, now, now)
	if err != nil {
		return nil, err
	}

	items := func(rows []RankItem) []any {
		out := make([]any, 0, len(rows))
		for _, row := range rows {
			out = append(out, map[string]any{
				"key":   row.Key,
				"label": row.Label,
				"count": row.Count,
			})
		}
		return out
	}

	var streamerEmotes any
	var streamerEmoteUses any
	if catalog.Status != "unavailable" {
		streamerEmotes = items(data.StreamerEmotes)
		streamerEmoteUses = data.StreamerTotal
	}

	var commandRuns, emoteUses float64
	var coverageStartedAt any
	for _, total := range data.Totals {
		switch total.Kind {
		case "command":
			commandRuns = total.Count
		case "emote":
			emoteUses = total.Count
		case "coverage":
			if total.FirstAt != nil {
				coverageStartedAt = *total.FirstAt
			}
		}
	}

	var checkedAt any
	if catalog.CheckedAt != nil {
		checkedAt = *catalog.CheckedAt
	}
	return map[string]any{
		"days":              days,
		"from":              from,
		"to":                now,
		"streamerEmotes":    streamerEmotes,
		"streamerEmoteUses": streamerEmoteUses,
		"emoteCatalog":      map[string]any{"status": catalog.Status, "checkedAt": checkedAt},
		"commands":          items(data.Commands),
		"emotes":            items(data.Emotes),
		"pending":           pending,
		"commandRuns":       commandRuns,
		"emoteUses":         emoteUses,
		"coverageStartedAt": coverageStartedAt,
	}, nil
}

// RefreshDashboardActivityOnce claims one due channel summary, builds both
// periods with the bounded emote catalog and publishes with an owner fence.
func RefreshDashboardActivityOnce(ctx context.Context, store DashboardSummaryStore, catalog EmoteCatalog, clock Clock, newOwner func() string) (bool, error) {
	now := Now(clock).UTC()
	owner := ""
	if newOwner != nil {
		owner = newOwner()
	}
	if owner == "" {
		owner = NewUUID()
	}
	claim, err := store.ClaimDashboardSummary(ctx, owner, now, now.Add(DashboardActivityLease))
	if err != nil {
		return false, err
	}
	if claim == nil {
		return false, nil
	}
	channelID := claim.ChannelID

	result, refreshErr := func() (bool, error) {
		catalogValue := BoundedEmoteCatalog(ctx, catalog, clock, channelID)
		period7, err := buildDashboardPeriod(ctx, store, channelID, 7, now, catalogValue)
		if err != nil {
			return false, err
		}
		period30, err := buildDashboardPeriod(ctx, store, channelID, 30, now, catalogValue)
		if err != nil {
			return false, err
		}
		payload := map[string]any{"7": period7, "30": period30}
		published, err := store.PublishDashboardSummary(ctx, channelID, owner, Now(clock).UTC(), payload, now)
		if err != nil {
			return false, err
		}
		if !published {
			return false, ErrDashboardSummaryLeaseLost
		}
		if err := store.RescheduleDashboardSummary(ctx, channelID, owner, Now(clock).UTC(), now, now.Add(DashboardRefreshDelay)); err != nil {
			return false, err
		}
		return true, nil
	}()

	if refreshErr != nil {
		failNow := Now(clock).UTC()
		cleanupCtx, cancel := CleanupContext(ctx)
		_ = store.FailDashboardSummary(cleanupCtx, channelID, owner, failNow, failNow.Add(DashboardFailureDelay))
		cancel()
	}
	cleanupCtx, cancel := CleanupContext(ctx)
	_ = store.ReleaseDashboardSummary(cleanupCtx, channelID, owner, Epoch())
	cancel()
	return result, refreshErr
}
