package main

import (
	"context"
	_ "embed"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Stream engagement is an owner report of observed live broadcasts. It
// returns aggregates only, never refs: the whole ecosystem, or one creator
// across all of its accounts. Coverage means an observed bot status, not
// connected socket time. See engagement.sql for the definitions.

//go:embed engagement.sql
var engagementSQL string

const maxEngagementDays = 1827

type engagementWindow struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	Days int       `json:"days"`
}

// Stream states are exclusive: used, quiet_enabled, disabled and unknown
// add up to streams. Enabled counts streams with any enabled observation,
// used ones included. Rates are null without a denominator.
type engagementTotals struct {
	Creators         int64    `json:"creators"`
	Channels         int64    `json:"channels"`
	Streams          int64    `json:"streams"`
	Closed           int64    `json:"closed"`
	Used             int64    `json:"used"`
	QuietEnabled     int64    `json:"quiet_enabled"`
	Disabled         int64    `json:"disabled"`
	Unknown          int64    `json:"unknown"`
	Enabled          int64    `json:"enabled"`
	Coverage         *float64 `json:"coverage"`
	UseRate          *float64 `json:"use_rate"`
	RepeatedCreators int64    `json:"repeated_creators"`
	LongestStreak    int64    `json:"longest_streak"`
	Seconds          float64  `json:"seconds"`
	CoveredSeconds   float64  `json:"covered_seconds"`
	Uses             int64    `json:"uses"`
	TimedUses        int64    `json:"timed_uses"`
	UsesPerHour      *float64 `json:"uses_per_hour"`
	UsesPerStream    *float64 `json:"uses_per_stream"`
	DistinctModules  int64    `json:"distinct_modules"`
}

type engagementPlatforms struct {
	Twitch engagementTotals `json:"twitch"`
	Kick   engagementTotals `json:"kick"`
}

type engagementDepth struct {
	Quiet      int64 `json:"quiet"`
	Exploring  int64 `json:"exploring"`
	Adopting   int64 `json:"adopting"`
	Integrated int64 `json:"integrated"`
	Power      int64 `json:"power"`
}

type engagementModule struct {
	Uses     int64    `json:"uses"`
	Streams  int64    `json:"streams"`
	Creators int64    `json:"creators"`
	PerHour  *float64 `json:"per_hour"`
}

type engagementMeasurements struct {
	TTSCharacters   int64             `json:"tts_characters"`
	TTSCreditsSpent int64             `json:"tts_credits_spent"`
	Moderation      []moderationTotal `json:"moderation"`
}

// Next-broadcast usage between adjacent episodes of one creator. It
// describes observed broadcasts, not a causal effect.
type engagementRepeat struct {
	Eligible int64    `json:"eligible"`
	Returned int64    `json:"returned"`
	Rate     *float64 `json:"rate"`
}

type engagementDay struct {
	Date    string  `json:"date"`
	Streams int64   `json:"streams"`
	Used    int64   `json:"used"`
	Uses    int64   `json:"uses"`
	Seconds float64 `json:"seconds"`
}

type engagementReport struct {
	Window              engagementWindow            `json:"window"`
	Totals              engagementTotals            `json:"totals"`
	Platforms           engagementPlatforms         `json:"platforms"`
	ActiveCreators      int64                       `json:"active_creators"`
	ModuleCreators      int64                       `json:"module_creators"`
	EnabledOnlyCreators int64                       `json:"enabled_only_creators"`
	Depth               engagementDepth             `json:"depth"`
	Modules             map[string]engagementModule `json:"modules"`
	Measurements        engagementMeasurements      `json:"measurements"`
	Metrics             map[string]map[string]int64 `json:"metrics"`
	Repeat              engagementRepeat            `json:"repeat"`
	Daily               []engagementDay             `json:"daily"`
}

// engagementGroup is one statement row: "all" or one platform.
type engagementGroup struct {
	Group    string `json:"grp"`
	Pairs    int64  `json:"pairs"`
	Returned int64  `json:"returned"`
	engagementTotals
}

type engagementModuleRow struct {
	Module   string `json:"module"`
	Uses     int64  `json:"uses"`
	Streams  int64  `json:"streams"`
	Creators int64  `json:"creators"`
	Timed    int64  `json:"timed"`
}

type engagementMetricRow struct {
	Module string `json:"module"`
	Metric string `json:"metric"`
	Value  int64  `json:"value"`
}

// engagementQuery fixes the creator filter in the text instead of using a
// generic "$3 IS NULL OR ..." plan, so each scan keeps its index.
func engagementQuery(from, to time.Time, creator string) (string, []any) {
	if creator == "" {
		return strings.ReplaceAll(engagementSQL, "{{creator}}", ""), []any{from, to}
	}
	return strings.ReplaceAll(engagementSQL, "{{creator}}", "AND creator_ref = $3"), []any{from, to, creator}
}

// engagement reads one repeatable-read snapshot in one statement. An empty
// creator is the aggregate. PostgreSQL does the per-stream work, so memory
// here is bounded by the platform, module, metric, moderation and date
// vocabularies.
func (s *pgStore) engagement(ctx context.Context, days int, now time.Time, creator string) (*engagementReport, error) {
	if days < 1 || days > maxEngagementDays {
		return nil, invalid("days must be between 1 and %d", maxEngagementDays)
	}
	if creator != "" && !isLowerHex(creator, 64) {
		return nil, invalid("creator reference must be 64 lowercase hex characters")
	}
	pool := s.pool.Load()
	if pool == nil {
		return nil, errNotReady
	}
	to := now.UTC().Truncate(time.Microsecond)
	from := to.Add(-time.Duration(days) * 24 * time.Hour)
	if start := historyStart(to); from.Before(start) {
		from = start
	}
	out := &engagementReport{Window: engagementWindow{From: from, To: to, Days: days}}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	var (
		groups     []engagementGroup
		depth      engagementDepth
		moduleRows []engagementModuleRow
		metricRows []engagementMetricRow
	)
	query, args := engagementQuery(from, to, creator)
	if err := tx.QueryRow(ctx, query, args...).Scan(&groups, &out.ActiveCreators, &out.ModuleCreators, &depth,
		&moduleRows, &out.Measurements.TTSCharacters, &out.Measurements.TTSCreditsSpent, &out.Measurements.Moderation,
		&metricRows, &out.Daily); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	out.finish(groups, depth, moduleRows, metricRows)
	return out, nil
}

// finish fills every fixed key, computes the rates and keeps arrays non-null.
func (out *engagementReport) finish(groups []engagementGroup, depth engagementDepth, moduleRows []engagementModuleRow, metricRows []engagementMetricRow) {
	for _, g := range groups {
		switch g.Group {
		case "all":
			out.Totals = g.engagementTotals
			out.Repeat = engagementRepeat{Eligible: g.Pairs, Returned: g.Returned}
		case "twitch":
			out.Platforms.Twitch = g.engagementTotals
		case "kick":
			out.Platforms.Kick = g.engagementTotals
		}
	}
	for _, t := range []*engagementTotals{&out.Totals, &out.Platforms.Twitch, &out.Platforms.Kick} {
		t.Coverage = engagementRatio(t.Used+t.QuietEnabled, t.Streams)
		t.UseRate = engagementRatio(t.Used, t.Streams)
		t.UsesPerHour = engagementPerHour(t.TimedUses, t.Seconds)
		t.UsesPerStream = engagementRatio(t.Uses, t.Streams)
	}
	out.Repeat.Rate = engagementRatio(out.Repeat.Returned, out.Repeat.Eligible)

	// Creators with streams but no module use on any of them are quiet.
	depth.Quiet = max(out.Totals.Creators-depth.Exploring-depth.Adopting-depth.Integrated-depth.Power, 0)
	out.Depth = depth
	out.EnabledOnlyCreators = max(out.ActiveCreators-out.ModuleCreators, 0)

	timed := make(map[string]int64, len(moduleRows))
	out.Modules = make(map[string]engagementModule, len(modules))
	for name := range modules {
		out.Modules[name] = engagementModule{}
	}
	for _, row := range moduleRows {
		if modules[row.Module] {
			out.Modules[row.Module] = engagementModule{Uses: row.Uses, Streams: row.Streams, Creators: row.Creators}
			timed[row.Module] = row.Timed
		}
	}
	for name, m := range out.Modules {
		m.PerHour = engagementPerHour(timed[name], out.Totals.Seconds)
		out.Modules[name] = m
	}

	out.Metrics = make(map[string]map[string]int64, len(moduleMetrics))
	for module, names := range moduleMetrics {
		out.Metrics[module] = make(map[string]int64, len(names))
		for name := range names {
			out.Metrics[module][name] = 0
		}
	}
	for _, row := range metricRows {
		if out.Metrics[row.Module] == nil {
			out.Metrics[row.Module] = map[string]int64{}
		}
		out.Metrics[row.Module][row.Metric] += row.Value
	}
	if out.Measurements.Moderation == nil {
		out.Measurements.Moderation = []moderationTotal{}
	}
	if out.Daily == nil {
		out.Daily = []engagementDay{}
	}
}

func engagementRatio(n, d int64) *float64 {
	if d <= 0 {
		return nil
	}
	v := float64(n) / float64(d)
	return &v
}

// engagementPerHour divides by closed creator hours, not by online uptime.
func engagementPerHour(uses int64, seconds float64) *float64 {
	if seconds <= 0 {
		return nil
	}
	v := float64(uses) * 3600 / seconds
	return &v
}
