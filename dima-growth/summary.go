package main

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// summary holds aggregate counts only: no refs, IDs or campaign text.
type summary struct {
	Enrollment         enrollment              `json:"enrollment"`
	ProductActions     map[string]productTotal `json:"product_actions"`
	Measurements       measurements            `json:"measurements"`
	Window             summaryWindow           `json:"window"`
	Visitors           int64                   `json:"visitors"`
	Signups            int64                   `json:"signups"`
	ActiveCreators     int64                   `json:"active_creators"`
	ActiveChannels     int64                   `json:"active_channels"`
	AuthorizedChannels int64                   `json:"authorized_channels"`
	EcosystemChannels  int64                   `json:"ecosystem_channels"`
	Creators3Plus      int64                   `json:"creators_3plus"`
	Modules            map[string]int64        `json:"modules"`
	Funnel             []funnelStep            `json:"funnel"`
	Attribution        attribution             `json:"attribution"`
	Acquisition        []sourceRow             `json:"acquisition"`
	Samples            samples                 `json:"samples"`
}

type summaryWindow struct {
	Days           int       `json:"days"`
	From           time.Time `json:"from"`
	To             time.Time `json:"to"`
	RetentionYears int       `json:"retention_years"`
}

type funnelStep struct {
	Step                   string  `json:"step"`
	Unit                   string  `json:"unit"`
	Count                  int64   `json:"count"`
	ConversionFromPrevious float64 `json:"conversion_from_previous"`
}

type attribution struct {
	Model               string `json:"model"`
	AttributedSignups   int64  `json:"attributed_signups"`
	UnattributedSignups int64  `json:"unattributed_signups"`
	AttributedActivated int64  `json:"attributed_activated"`
}

type sourceRow struct {
	Source    string `json:"source"`
	Visitors  int64  `json:"visitors"`
	Signups   int64  `json:"signups"`
	Activated int64  `json:"activated"`
}

type productTotal struct {
	Events   int64 `json:"events"`
	Creators int64 `json:"creators"`
}

type samples struct {
	Events              int64 `json:"events"`
	VisitEvents         int64 `json:"visit_events"`
	SignupEvents        int64 `json:"signup_events"`
	LinkEvents          int64 `json:"link_events"`
	ModuleUsedEvents    int64 `json:"module_used_events"`
	ModuleActivityTotal int64 `json:"module_activity_total"`
}

// All grouped keys are validated ASCII enums or hex pseudonyms. Bytewise
// collation avoids expensive locale comparisons on long shared prefixes.
const summaryCountsSQL = `
SELECT
    count(*),
    count(*) FILTER (WHERE type = 'visit'),
    count(*) FILTER (WHERE type = 'signup'),
    count(*) FILTER (WHERE type = 'link'),
    count(*) FILTER (WHERE type = 'module_used'),
    coalesce(sum(activity_count) FILTER (WHERE type = 'module_used'), 0),
    count(DISTINCT anon_ref COLLATE "C") FILTER (WHERE type = 'visit')
FROM growth_analytics_events
WHERE occurred_at >= $1 AND occurred_at <= $2`

// Active creators and channels: a successful module use in any scope or an
// observed live stream with the bot enabled. Observations project the
// authorized scope. Samples, modules and creators_3plus stay module uses.
const summaryActiveSQL = `
SELECT
    count(DISTINCT creator_ref COLLATE "C"),
    count(DISTINCT platform COLLATE "C" || ':' || channel_ref),
    count(DISTINCT platform COLLATE "C" || ':' || channel_ref) FILTER (WHERE scope = 'authorized'),
    count(DISTINCT platform COLLATE "C" || ':' || channel_ref) FILTER (WHERE scope = 'ecosystem')
FROM growth_creator_activity
WHERE occurred_at >= $1 AND occurred_at <= $2`

const summaryCreators3PlusSQL = `
SELECT count(*) FROM (
    SELECT creator_ref COLLATE "C" FROM growth_analytics_events
    WHERE type = 'module_used' AND creator_ref IS NOT NULL AND occurred_at >= $1 AND occurred_at <= $2
    GROUP BY creator_ref COLLATE "C" HAVING count(DISTINCT module COLLATE "C") >= 3
) c`

const summaryModulesSQL = `
SELECT module COLLATE "C", count(DISTINCT platform COLLATE "C" || ':' || channel_ref)
FROM growth_analytics_events
WHERE type = 'module_used' AND occurred_at >= $1 AND occurred_at <= $2
GROUP BY module COLLATE "C"`

const summaryVisitorsBySourceSQL = `
SELECT source, count(DISTINCT anon_ref COLLATE "C")
FROM growth_analytics_events
WHERE type = 'visit' AND occurred_at >= $1 AND occurred_at <= $2
GROUP BY source`

// First-touch attribution: for each creator whose first signup is in the
// window, the earliest in-window visit by any of their linked anonymous refs
// at or before the signup. Activated = module_used by that creator at or
// after the signup, inside the window.
const summaryAttributionSQL = `
WITH signed AS (
    SELECT creator_ref, min(occurred_at) AS signed_at
    FROM growth_analytics_events WHERE type = 'signup' AND occurred_at >= $3 GROUP BY creator_ref
), touch AS (
    SELECT DISTINCT ON (s.creator_ref) s.creator_ref, s.signed_at, v.source
    FROM signed s
    JOIN growth_identity_links l ON l.creator_ref = s.creator_ref AND l.linked_at >= $3 AND l.linked_at <= $2
    JOIN growth_analytics_events v ON v.type = 'visit' AND v.anon_ref = l.anon_ref
        AND v.occurred_at >= $1 AND v.occurred_at <= s.signed_at
    WHERE s.signed_at >= $1 AND s.signed_at <= $2
    ORDER BY s.creator_ref, v.occurred_at, v.event_id
), scored AS (
    SELECT t.source, EXISTS (
        SELECT 1 FROM growth_analytics_events m
        WHERE m.type = 'module_used' AND m.creator_ref = t.creator_ref
          AND m.occurred_at >= t.signed_at AND m.occurred_at <= $2) AS activated
    FROM touch t
)
SELECT source, count(*), count(*) FILTER (WHERE activated)
FROM scored
GROUP BY source`

func (s *pgStore) summary(ctx context.Context, days int, now time.Time) (*summary, error) {
	pool := s.pool.Load()
	if pool == nil {
		return nil, errNotReady
	}
	to := now.UTC().Truncate(time.Microsecond)
	from := to.Add(-time.Duration(days) * 24 * time.Hour)
	if start := historyStart(to); from.Before(start) {
		from = start
	}
	out := &summary{
		Window:  summaryWindow{Days: days, From: from, To: to, RetentionYears: historyYears},
		Modules: make(map[string]int64, len(modules)),
	}
	for m := range modules {
		out.Modules[m] = 0
	}

	// One snapshot so every number describes the same data.
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())

	sm := &out.Samples
	if err := tx.QueryRow(ctx, summaryCountsSQL, from, to).Scan(
		&sm.Events, &sm.VisitEvents, &sm.SignupEvents, &sm.LinkEvents, &sm.ModuleUsedEvents, &sm.ModuleActivityTotal,
		&out.Visitors,
	); err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, summaryActiveSQL, from, to).Scan(
		&out.ActiveCreators, &out.ActiveChannels, &out.AuthorizedChannels, &out.EcosystemChannels,
	); err != nil {
		return nil, err
	}
	out.Enrollment, err = readEnrollment(ctx, tx, from, to, out.Visitors)
	if err != nil {
		return nil, err
	}
	out.Signups = out.Enrollment.Signups
	if err := tx.QueryRow(ctx, summaryCreators3PlusSQL, from, to).Scan(&out.Creators3Plus); err != nil {
		return nil, err
	}
	if err := scanCounts(ctx, tx, summaryModulesSQL, from, to, func(k string, n int64) {
		out.Modules[k] = n
	}); err != nil {
		return nil, err
	}

	bySource := make(map[string]*sourceRow, len(sources))
	for src := range sources {
		bySource[src] = &sourceRow{Source: src}
	}
	row := func(src string) *sourceRow {
		r, ok := bySource[src]
		if !ok { // a source removed from the list but still stored
			r = &sourceRow{Source: src}
			bySource[src] = r
		}
		return r
	}
	if err := scanCounts(ctx, tx, summaryVisitorsBySourceSQL, from, to, func(k string, n int64) {
		row(k).Visitors = n
	}); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, summaryAttributionSQL, from, to, historyStart(to))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var src string
		var signups, activated int64
		if err := rows.Scan(&src, &signups, &activated); err != nil {
			rows.Close()
			return nil, err
		}
		r := row(src)
		r.Signups, r.Activated = signups, activated
		out.Attribution.AttributedSignups += signups
		out.Attribution.AttributedActivated += activated
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// A save is distinct from a runtime use. Counting purchases here never
	// places buyers into a promotional audience.
	rows, err = tx.Query(ctx, `SELECT e.product_action,count(*),count(DISTINCT e.creator_ref COLLATE "C")
 FROM growth_product_events e WHERE occurred_at BETWEEN $1 AND $2
 AND NOT EXISTS (SELECT FROM growth_preferences p WHERE p.creator_ref=e.creator_ref AND NOT p.product_analytics)
 GROUP BY e.product_action`, from, to)
	if err != nil {
		return nil, err
	}
	out.ProductActions = map[string]productTotal{}
	for rows.Next() {
		var action string
		var total productTotal
		if err := rows.Scan(&action, &total.Events, &total.Creators); err != nil {
			rows.Close()
			return nil, err
		}
		out.ProductActions[action] = total
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out.Measurements, err = measure(ctx, tx, from, to, "")
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	finishSummary(out, bySource)
	return out, nil
}

func finishSummary(out *summary, bySource map[string]*sourceRow) {
	out.Attribution.Model = "first_touch_visit_before_signup"
	out.Attribution.UnattributedSignups = max(out.Signups-out.Attribution.AttributedSignups, 0)
	out.Funnel = []funnelStep{
		{Step: "visit", Unit: "anonymous_visitors", Count: out.Visitors},
		{Step: "signup", Unit: "creators", Count: out.Attribution.AttributedSignups},
		{Step: "activity", Unit: "creators", Count: out.Attribution.AttributedActivated},
	}
	for i := 1; i < len(out.Funnel); i++ {
		out.Funnel[i].ConversionFromPrevious = ratio(out.Funnel[i].Count, out.Funnel[i-1].Count)
	}
	out.Acquisition = make([]sourceRow, 0, len(bySource))
	for _, r := range bySource {
		out.Acquisition = append(out.Acquisition, *r)
	}
	sort.Slice(out.Acquisition, func(i, j int) bool {
		a, b := out.Acquisition[i], out.Acquisition[j]
		if a.Visitors != b.Visitors {
			return a.Visitors > b.Visitors
		}
		if a.Signups != b.Signups {
			return a.Signups > b.Signups
		}
		return a.Source < b.Source
	})
}

func ratio(n, d int64) float64 {
	if d <= 0 {
		return 0
	}
	return math.Round(float64(n)/float64(d)*10000) / 10000
}

func scanCounts(ctx context.Context, tx pgx.Tx, sql string, from, to time.Time, each func(string, int64)) error {
	rows, err := tx.Query(ctx, sql, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			return err
		}
		each(k, n)
	}
	return rows.Err()
}
