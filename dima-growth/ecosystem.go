package main

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type ecosystemReport struct {
	Window    summaryWindow `json:"window"`
	Active1   int64         `json:"active_creators_1d"`
	Active7   int64         `json:"active_creators_7d"`
	Active30  int64         `json:"active_creators_30d"`
	New       int64         `json:"new_creators"`
	Retained  int64         `json:"retained_creators"`
	Returning int64         `json:"returning_creators"`
	Inactive  int64         `json:"inactive_creators"`
	// Active in the current 30 days only through enabled stream observations,
	// with no module use in that window.
	EnabledOnly int64         `json:"enabled_only_creators"`
	Goal        ecosystemGoal `json:"goal"`
	channelActivity
	Modules      map[string]*moduleActivity `json:"modules"`
	Bands        map[string]*membership     `json:"bands"`
	Pairs        []modulePair               `json:"pairs"`
	Retention    usageRetention             `json:"retention"`
	Metrics      metricTotals               `json:"metrics"`
	Measurements measurements               `json:"measurements"`
	Streams      streamTotals               `json:"streams"`
}

type ecosystemGoal struct {
	Year           int     `json:"year"`
	ActiveCreators int64   `json:"active_creators"`
	Remaining      int64   `json:"remaining"`
	Progress       float64 `json:"progress"`
}

type channelActivity struct {
	Uses       int64 `json:"uses"`
	Channels   int64 `json:"active_channels"`
	Authorized int64 `json:"authorized_channels"`
	Ecosystem  int64 `json:"ecosystem_channels"`
	Configured int64 `json:"feature_configured"`
}

type moduleActivity struct {
	channelActivity
	Active   int64 `json:"active_creators"`
	Adopted  int64 `json:"adopted_creators"`
	Lost     int64 `json:"lost_creators"`
	Retained int64 `json:"retained_creators"`
}

// Retention is any current use by a previous member, even if they changed
// bands or now use different modules. Pairs are unordered and non-exclusive.
type membership struct {
	Creators int64    `json:"creators"`
	Previous int64    `json:"previous_creators"`
	Retained int64    `json:"retained_creators"`
	Rate     *float64 `json:"rate"`
}

func (m *membership) finish() {
	if m.Previous > 0 {
		r := ratio(m.Retained, m.Previous)
		m.Rate = &r
	}
}

type modulePair struct {
	Modules [2]string `json:"modules"`
	membership
}

type usageRetention struct {
	Days    int          `json:"days"`
	Signups int64        `json:"signups"`
	D1      returnWindow `json:"d1"`
	D7      returnWindow `json:"d7"`
	D30     returnWindow `json:"d30"`
	D90     returnWindow `json:"d90"`
}

// Activity is a successful module use in any scope or an observed live
// stream with the bot enabled (growth_creator_activity, module NULL). The two
// 30-day periods do not overlap. Look further back only for creators missing
// from the previous period, using the partial creator/time indexes. Their
// current activity already establishes analytics eligibility.
const creatorLifecycleSQL = `
WITH active AS (
    SELECT creator_ref, max(occurred_at) AS latest, min(occurred_at) < $1 AS previous,
           coalesce(bool_or(module IS NOT NULL) FILTER (WHERE occurred_at >= $1), false) AS used_module
    FROM growth_creator_activity
    WHERE creator_ref IS NOT NULL AND occurred_at BETWEEN $2 AND $3
    GROUP BY creator_ref
)
SELECT count(*) FILTER (WHERE latest >= $4),
       count(*) FILTER (WHERE latest >= $5),
       count(*) FILTER (WHERE latest >= $1),
       count(*) FILTER (WHERE latest >= $1 AND previous),
       count(*) FILTER (WHERE latest < $1),
       count(*) FILTER (WHERE NOT previous AND (EXISTS (
           SELECT FROM growth_events e
           WHERE e.type='module_used' AND e.creator_ref=a.creator_ref
             AND e.occurred_at >= $6 AND e.occurred_at < $2
       ) OR EXISTS (
           SELECT FROM growth_stream_observations o
           WHERE o.bot_state='enabled' AND o.creator_ref=a.creator_ref
             AND o.occurred_at >= $6 AND o.occurred_at < $2
       ))),
       count(*) FILTER (WHERE latest >= $1 AND NOT used_module)
FROM active a`

// Reduce repeated uses to a creator/module row before forming combinations.
// The result is bounded by the module vocabulary, never the number of users.
// A retained module requires use of that same module in both periods. Module
// counts, bands and pairs use real module uses only (an enabled observation
// has module NULL); band and pair retention accepts any current activity.
const adoptionSQL = `
WITH activity AS (
    SELECT creator_ref,module,max(occurred_at) >= $1 AS recent,min(occurred_at) < $1 AS previous
    FROM growth_creator_activity
    WHERE creator_ref IS NOT NULL AND occurred_at BETWEEN $2 AND $3
    GROUP BY creator_ref,module
), creators AS (
    SELECT creator_ref, array_agg(module) FILTER (WHERE recent AND module IS NOT NULL) AS recent_modules,
           array_agg(module) FILTER (WHERE previous AND module IS NOT NULL) AS previous_modules,
           bool_or(recent) AS still_active
    FROM activity GROUP BY creator_ref
), periods AS (
    SELECT p.names, p.recent, c.still_active
    FROM creators c CROSS JOIN LATERAL
        (VALUES (c.recent_modules,true),(c.previous_modules,false)) p(names,recent)
    WHERE p.names IS NOT NULL
), bands AS (
    SELECT CASE WHEN cardinality(names)=1 THEN 'exploring'
                WHEN cardinality(names)<=3 THEN 'adopting'
                WHEN cardinality(names)<=5 THEN 'integrated'
                ELSE 'power' END AS band, recent, still_active FROM periods
)
SELECT 'module',module,'',count(*) FILTER (WHERE recent),count(*) FILTER (WHERE previous),
       count(*) FILTER (WHERE recent AND previous)
FROM activity WHERE module IS NOT NULL GROUP BY module
UNION ALL
SELECT 'band',band,'',count(*) FILTER (WHERE recent),count(*) FILTER (WHERE NOT recent),
       count(*) FILTER (WHERE NOT recent AND still_active)
FROM bands GROUP BY band
UNION ALL
SELECT 'pair',a.name,b.name,count(*) FILTER (WHERE recent),count(*) FILTER (WHERE NOT recent),
       count(*) FILTER (WHERE NOT recent AND still_active)
FROM periods CROSS JOIN LATERAL unnest(names) a(name) CROSS JOIN LATERAL unnest(names) b(name)
WHERE a.name COLLATE "C" < b.name
GROUP BY a.name,b.name
ORDER BY 1,2,3`

func (out *ecosystemReport) readAdoption(ctx context.Context, tx pgx.Tx) error {
	from, to := out.Window.From, out.Window.To
	prior := from.Add(-30 * 24 * time.Hour)
	if err := tx.QueryRow(ctx, creatorLifecycleSQL, from, prior, to, to.Add(-24*time.Hour), to.Add(-7*24*time.Hour), historyStart(to)).Scan(
		&out.Active1, &out.Active7, &out.Active30, &out.Retained, &out.Inactive, &out.Returning, &out.EnabledOnly); err != nil {
		return err
	}
	out.New = out.Active30 - out.Retained - out.Returning
	out.Goal = ecosystemGoal{Year: 2027, ActiveCreators: 1000}
	out.Goal.Remaining = max(0, out.Goal.ActiveCreators-out.Active30)
	out.Goal.Progress = ratio(out.Active30, out.Goal.ActiveCreators)
	out.Bands = map[string]*membership{"exploring": {}, "adopting": {}, "integrated": {}, "power": {}}
	out.Pairs = []modulePair{}
	rows, err := tx.Query(ctx, adoptionSQL, from, prior, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, first, second string
		var m membership
		if err := rows.Scan(&kind, &first, &second, &m.Creators, &m.Previous, &m.Retained); err != nil {
			return err
		}
		switch kind {
		case "module":
			mod := out.module(first)
			mod.Active, mod.Retained = m.Creators, m.Retained
			mod.Adopted, mod.Lost = m.Creators-m.Retained, m.Previous-m.Retained
		case "band":
			m.finish()
			out.Bands[first] = &m
		case "pair":
			m.finish()
			out.Pairs = append(out.Pairs, modulePair{Modules: [2]string{first, second}, membership: m})
		}
	}
	return rows.Err()
}

func (out *ecosystemReport) module(name string) *moduleActivity {
	if out.Modules[name] == nil {
		out.Modules[name] = &moduleActivity{}
	}
	return out.Modules[name]
}

// A channel is qualified by platform. Activity in both scopes counts once
// overall and once in each scope. Unattributed uses count here too. Enabled
// stream observations (authorized scope, zero uses) make a channel active
// overall but never in a module row: GROUPING tells the overall set apart
// from the observations' NULL module.
const channelActivitySQL = `
WITH channels AS (
    SELECT module,GROUPING(module)=1 AS overall,platform,channel_ref,bool_or(scope='authorized') AS authorized,
           bool_or(scope='ecosystem') AS ecosystem,sum(activity_count) AS uses
    FROM growth_creator_activity
    WHERE occurred_at BETWEEN $1 AND $2
    GROUP BY GROUPING SETS ((module,platform,channel_ref),(platform,channel_ref))
)
SELECT coalesce(module,''),sum(uses)::bigint,count(*),
       count(*) FILTER (WHERE authorized),count(*) FILTER (WHERE ecosystem)
FROM channels WHERE overall OR module IS NOT NULL GROUP BY module`

func (out *ecosystemReport) readChannels(ctx context.Context, tx pgx.Tx) error {
	from, to := out.Window.From, out.Window.To
	rows, err := tx.Query(ctx, channelActivitySQL, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var module string
		var a channelActivity
		if err := rows.Scan(&module, &a.Uses, &a.Channels, &a.Authorized, &a.Ecosystem); err != nil {
			return err
		}
		if module == "" {
			out.channelActivity = a
		} else {
			out.module(module).channelActivity = a
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return scanCounts(ctx, tx, `SELECT module,count(*) FROM growth_analytics_enrollment
 WHERE type='feature_configured' AND occurred_at BETWEEN $1 AND $2 GROUP BY module`, from, to, func(module string, n int64) {
		out.module(module).Configured = n
		out.Configured += n
	})
}

// Match enrollment's first retained signup and full 24-hour day windows,
// using real activity (a module use or an enabled stream observation) instead
// of dashboard visits. Each indexed lookup can stop at the first qualifying
// activity by the eligible signup's creator.
const usageRetentionSQL = `
WITH signed AS (
    SELECT creator_ref,min(occurred_at) AS signed_at
    FROM growth_analytics_events
    WHERE type='signup' AND occurred_at BETWEEN $1 AND $2
    GROUP BY creator_ref HAVING min(occurred_at) >= $3
), windows AS (
    SELECT h,creator_ref,signed_at+h*interval '1 hour' AS starts,
           signed_at+(h+24)*interval '1 hour' AS ends
    FROM (VALUES (24),(168),(720),(2160)) days(h) LEFT JOIN signed ON true
)
SELECT h,count(creator_ref),count(*) FILTER (WHERE ends <= $2),
       count(*) FILTER (WHERE ends <= $2 AND (EXISTS (
           SELECT FROM growth_events e WHERE e.type='module_used' AND e.creator_ref=w.creator_ref
             AND e.occurred_at >= w.starts AND e.occurred_at < w.ends
       ) OR EXISTS (
           SELECT FROM growth_stream_observations o WHERE o.bot_state='enabled' AND o.creator_ref=w.creator_ref
             AND o.occurred_at >= w.starts AND o.occurred_at < w.ends
       )))
FROM windows w GROUP BY h ORDER BY h`

func (out *usageRetention) read(ctx context.Context, tx pgx.Tx, to time.Time) error {
	out.Days = 365
	rows, err := tx.Query(ctx, usageRetentionSQL, historyStart(to), to, to.Add(-365*24*time.Hour))
	if err != nil {
		return err
	}
	defer rows.Close()
	for _, w := range []*returnWindow{&out.D1, &out.D7, &out.D30, &out.D90} {
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return pgx.ErrNoRows
		}
		if err := rows.Scan(&w.FromHourInclusive, &out.Signups, &w.Eligible, &w.Returned); err != nil {
			return err
		}
		w.finish(out.Signups)
	}
	rows.Close()
	return rows.Err()
}

func (s *pgStore) ecosystem(ctx context.Context, now time.Time) (*ecosystemReport, error) {
	pool := s.pool.Load()
	if pool == nil {
		return nil, errNotReady
	}
	to := now.UTC().Truncate(time.Microsecond)
	from := to.Add(-30 * 24 * time.Hour)
	out := &ecosystemReport{
		Window:  summaryWindow{Days: 30, From: from, To: to, RetentionYears: historyYears},
		Modules: make(map[string]*moduleActivity, len(modules)),
	}
	for name := range modules {
		out.module(name)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	if err := out.readAdoption(ctx, tx); err != nil {
		return nil, err
	}
	if err := out.readChannels(ctx, tx); err != nil {
		return nil, err
	}
	if err := out.Retention.read(ctx, tx, to); err != nil {
		return nil, err
	}
	if out.Metrics, err = readMetrics(ctx, tx, from, to, ""); err != nil {
		return nil, err
	}
	if out.Measurements, err = measure(ctx, tx, from, to, ""); err != nil {
		return nil, err
	}
	if out.Streams, err = readStreams(ctx, tx, from, to, ""); err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}
