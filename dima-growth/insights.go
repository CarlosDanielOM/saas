package main

import (
	"context"
	_ "embed"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// insightsReport is owner-only and aggregate: no refs, IDs or campaign text.
// Every array is present, empty as []. Rates are null without a denominator.
type insightsReport struct {
	Window       insightsWindow     `json:"window"`
	Signups      int64              `json:"signups"`
	Stages       []insightStage     `json:"stages"`
	Weeks        []insightRetention `json:"weeks"`
	FirstModules []insightRetention `json:"first_modules"`
	Plans        []insightRetention `json:"plans"`
	Breadth      []insightRetention `json:"breadth"`
	Activity     insightActivity    `json:"activity"`
	Journeys     []insightJourney   `json:"journeys"`
	Features     []insightFeature   `json:"features"`
	Coverage     []insightCoverage  `json:"coverage"`
	Modules      []insightModule    `json:"modules"`
}

type insightsWindow struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	Days int       `json:"days"`
}

type insightRate struct {
	Eligible  int64    `json:"eligible"`
	Converted int64    `json:"converted"`
	Rate      *float64 `json:"rate"`
}

func (r *insightRate) finish() {
	r.Rate = nil
	if r.Eligible > 0 {
		v := float64(r.Converted) / float64(r.Eligible)
		r.Rate = &v
	}
}

type insightStage struct {
	Stage         string      `json:"stage"`
	Base          int64       `json:"base"`
	Completed     int64       `json:"completed"`
	MedianSeconds *float64    `json:"median_seconds"`
	P90Seconds    *float64    `json:"p90_seconds"`
	H1            insightRate `json:"h1"`
	H24           insightRate `json:"h24"`
	D7            insightRate `json:"d7"`
}

type insightRetention struct {
	Key      string      `json:"key"`
	Creators int64       `json:"creators"`
	D1       insightRate `json:"d1"`
	D7       insightRate `json:"d7"`
	D14      insightRate `json:"d14"`
	D30      insightRate `json:"d30"`
	D60      insightRate `json:"d60"`
	D90      insightRate `json:"d90"`
}

func (r *insightRetention) finish() {
	for _, rate := range []*insightRate{&r.D1, &r.D7, &r.D14, &r.D30, &r.D60, &r.D90} {
		rate.finish()
	}
}

type insightActivity struct {
	Weekly      insightRate     `json:"weekly"`
	Monthly     insightRate     `json:"monthly"`
	Inactive    int64           `json:"inactive"`
	Reactivated int64           `json:"reactivated"`
	Streaks     []insightStreak `json:"streaks"`
}

type insightStreak struct {
	Weeks    int   `json:"weeks"`
	Creators int64 `json:"creators"`
}

type insightJourney struct {
	First    string `json:"first"`
	Second   string `json:"second"`
	Creators int64  `json:"creators"`
}

type insightFeature struct {
	Module     string      `json:"module"`
	First      int64       `json:"first"`
	Second     int64       `json:"second"`
	Configured int64       `json:"configured"`
	NeverUsed  int64       `json:"never_used"`
	Used       int64       `json:"used"`
	Abandoned  insightRate `json:"abandoned"`
	Paid       insightRate `json:"paid"`
}

type insightCoverage struct {
	Source         string     `json:"source"`
	LastAt         *time.Time `json:"last_at"`
	Events         int64      `json:"events"`
	PreviousEvents int64      `json:"previous_events"`
}

type insightModule struct {
	Module     string     `json:"module"`
	LastUseAt  *time.Time `json:"last_use_at"`
	LastSaveAt *time.Time `json:"last_save_at"`
	Uses       int64      `json:"uses"`
	Saves      int64      `json:"saves"`
}

var (
	insightStageNames = [...]string{"registration", "authorization", "configuration", "activation", "repeat", "expansion"}
	insightSources    = [...]string{"acquisition", "enrollment", "runtime", "product", "commercial"}
)

const (
	insightStreakBins = 12
	insightWeek       = 7 * 24 * time.Hour
	insightMonth      = 30 * 24 * time.Hour
)

//go:embed insights_cohort.sql
var insightsCohortSQL string

//go:embed insights_activity.sql
var insightsActivitySQL string

//go:embed insights_indexes.sql
var insightIndexes string

//go:embed insights_coverage.sql
var insightsCoverageSQL string

func (out *insightsReport) readCohort(ctx context.Context, tx pgx.Tx, history time.Time) error {
	var stages []insightStage
	if err := tx.QueryRow(ctx, insightsCohortSQL, out.Window.From, out.Window.To, history).Scan(
		&out.Signups, &stages, &out.Weeks, &out.FirstModules, &out.Plans, &out.Breadth, &out.Journeys, &out.Features); err != nil {
		return err
	}
	// Every stage is always present in funnel order, even without a base.
	byName := make(map[string]insightStage, len(stages))
	for _, s := range stages {
		byName[s.Stage] = s
	}
	out.Stages = make([]insightStage, 0, len(insightStageNames))
	for _, name := range insightStageNames {
		s := byName[name]
		s.Stage = name
		out.Stages = append(out.Stages, s)
	}
	return nil
}

func (out *insightsReport) readActivity(ctx context.Context, tx pgx.Tx, history time.Time) error {
	to := out.Window.To
	starts := make([]time.Time, insightStreakBins)
	for i := range starts {
		starts[i] = to.Add(-time.Duration(insightStreakBins-i) * insightWeek)
	}
	a := &out.Activity
	return tx.QueryRow(ctx, insightsActivitySQL, to, starts, to.Add(-insightMonth), to.Add(-2*insightMonth), history).Scan(
		&a.Weekly.Eligible, &a.Weekly.Converted, &a.Monthly.Eligible, &a.Monthly.Converted,
		&a.Inactive, &a.Reactivated, &a.Streaks)
}

func (out *insightsReport) readCoverage(ctx context.Context, tx pgx.Tx, history time.Time) error {
	from, to := out.Window.From, out.Window.To
	feeds := make(map[string]*insightCoverage, len(insightSources))
	out.Coverage = make([]insightCoverage, len(insightSources))
	for i, name := range insightSources {
		out.Coverage[i].Source = name
		feeds[name] = &out.Coverage[i]
	}
	names := make([]string, 0, len(modules))
	for name := range modules {
		names = append(names, name)
	}
	sort.Strings(names)
	recognized := make(map[string]*insightModule, len(names))
	out.Modules = make([]insightModule, len(names))
	for i, name := range names {
		out.Modules[i].Module = name
		recognized[name] = &out.Modules[i]
	}
	rows, err := tx.Query(ctx, insightsCoverageSQL, from, to, history, from.Add(-to.Sub(from)), names)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var source string
		var module *string
		var received, latest *time.Time
		var events, previous, uses int64
		if err := rows.Scan(&source, &module, &received, &latest, &events, &previous, &uses); err != nil {
			return err
		}
		feed := feeds[source]
		feed.Events += events
		feed.PreviousEvents += previous
		feed.LastAt = laterTime(feed.LastAt, received)
		if module == nil || recognized[*module] == nil {
			continue
		}
		m := recognized[*module]
		if source == "enrollment" {
			m.LastSaveAt, m.Saves = laterTime(m.LastSaveAt, latest), m.Saves+events
		} else {
			m.LastUseAt, m.Uses = laterTime(m.LastUseAt, latest), m.Uses+uses
		}
	}
	return rows.Err()
}

func laterTime(current, candidate *time.Time) *time.Time {
	if candidate == nil || (current != nil && !candidate.After(*current)) {
		return current
	}
	t := candidate.UTC()
	return &t
}

// finish computes rates and fixes array order and presence. Segment keys
// sort by size for first modules and plans, chronologically for weeks and
// by breadth band otherwise.
func (out *insightsReport) finish() {
	for i := range out.Stages {
		s := &out.Stages[i]
		s.H1.finish()
		s.H24.finish()
		s.D7.finish()
	}
	for _, group := range []*[]insightRetention{&out.Weeks, &out.FirstModules, &out.Plans, &out.Breadth} {
		if *group == nil {
			*group = []insightRetention{}
		}
		for i := range *group {
			(*group)[i].finish()
		}
	}
	for _, group := range [][]insightRetention{out.FirstModules, out.Plans} {
		sort.SliceStable(group, func(i, j int) bool {
			if group[i].Creators != group[j].Creators {
				return group[i].Creators > group[j].Creators
			}
			return group[i].Key < group[j].Key
		})
	}
	out.Activity.Weekly.finish()
	out.Activity.Monthly.finish()
	if out.Activity.Streaks == nil {
		out.Activity.Streaks = []insightStreak{}
	}
	if out.Journeys == nil {
		out.Journeys = []insightJourney{}
	}
	if out.Features == nil {
		out.Features = []insightFeature{}
	}
	for i := range out.Features {
		out.Features[i].Abandoned.finish()
		out.Features[i].Paid.finish()
	}
}

// insights reads one repeatable-read snapshot. Activity uses fixed rolling
// 7- and 30-day windows ending at the report end; everything else uses the
// selected window. Results are aggregated in PostgreSQL, so memory here is
// bounded by the module, plan, week and stage vocabularies.
func (s *pgStore) insights(ctx context.Context, days int, now time.Time) (*insightsReport, error) {
	pool := s.pool.Load()
	if pool == nil {
		return nil, errNotReady
	}
	to := now.UTC().Truncate(time.Microsecond)
	from := to.Add(-time.Duration(days) * 24 * time.Hour)
	history := historyStart(to)
	if from.Before(history) {
		from = history
	}
	out := &insightsReport{Window: insightsWindow{From: from, To: to, Days: days}}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	if err := out.readCohort(ctx, tx, history); err != nil {
		return nil, err
	}
	if err := out.readActivity(ctx, tx, history); err != nil {
		return nil, err
	}
	if err := out.readCoverage(ctx, tx, history); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	out.finish()
	return out, nil
}
