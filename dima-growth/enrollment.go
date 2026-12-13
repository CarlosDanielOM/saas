package main

import (
	"context"
	"time"
)

type enrollment struct {
	Visitors                   int64             `json:"visitors"`
	RegistrationStarts         int64             `json:"registration_starts"`
	VisitorsStarted            int64             `json:"visitors_started"`
	Signups                    int64             `json:"signups"`
	SignupsAfterStart          int64             `json:"signups_after_start"`
	AuthorizedCreators         int64             `json:"authorized_creators"`
	Broadcasters               broadcasterCounts `json:"broadcasters"`
	FirstConfigurationCreators int64             `json:"first_configuration_creators"`
	FirstExecutionCreators     int64             `json:"first_execution_creators"`
	D7                         returnWindow      `json:"d7"`
	D30                        returnWindow      `json:"d30"`
}

type broadcasterCounts struct {
	Twitch platformCounts `json:"twitch"`
	Kick   platformCounts `json:"kick"`
}

type platformCounts struct {
	Accounts int64 `json:"accounts"`
	Creators int64 `json:"creators"`
}

type returnWindow struct {
	FromHourInclusive int      `json:"from_hour_inclusive"`
	ToHourExclusive   int      `json:"to_hour_exclusive"`
	Eligible          int64    `json:"eligible"`
	Returned          int64    `json:"returned"`
	Incomplete        int64    `json:"incomplete"`
	Rate              *float64 `json:"rate"`
}

func (w *returnWindow) finish(signups int64) {
	w.ToHourExclusive = w.FromHourInclusive + 24
	w.Incomplete = signups - w.Eligible
	if w.Eligible > 0 {
		r := ratio(w.Returned, w.Eligible)
		w.Rate = &r
	}
}

// Anonymous steps are distinct refs. The creator cohort includes every first
// retained signup in the window, even if a visit or start cannot be linked.
// Reduce authorizations and saves before matching executions so retries and
// multiple accounts cannot multiply either the creator or retention counts.
// Creator-only enrollment rows inherit the signed cohort's analytics filter.
const enrollmentSQL = `
WITH signed AS (
    SELECT creator_ref, min(occurred_at) AS signed_at
    FROM growth_analytics_events
    WHERE type='signup' AND occurred_at BETWEEN $3 AND $2
    GROUP BY creator_ref HAVING min(occurred_at) >= $1
), starts AS (
    SELECT anon_ref, min(occurred_at) AS first_start, max(occurred_at) AS last_start
    FROM growth_analytics_enrollment
    WHERE type='registration_started' AND occurred_at BETWEEN $1 AND $2
    GROUP BY anon_ref
), authorized AS (
    SELECT e.creator_ref, e.platform, e.channel_ref, min(e.occurred_at) AS authorized_at
    FROM signed s JOIN growth_enrollment_events e USING (creator_ref)
    WHERE e.type='account_authorized' AND e.account_role='broadcaster'
      AND e.occurred_at BETWEEN s.signed_at AND $2
    GROUP BY e.creator_ref,e.platform,e.channel_ref
), configured AS (
    SELECT e.creator_ref,e.platform,e.channel_ref,e.module,greatest(a.authorized_at,min(e.occurred_at)) AS ready_at
    FROM authorized a JOIN growth_enrollment_events e USING (creator_ref,platform,channel_ref)
    JOIN signed s ON s.creator_ref=a.creator_ref
    WHERE e.type='feature_configured' AND e.occurred_at BETWEEN s.signed_at AND $2
    GROUP BY e.creator_ref,e.platform,e.channel_ref,e.module,a.authorized_at
), milestones AS (
    SELECT count(DISTINCT c.creator_ref COLLATE "C") AS configured_count,
           count(DISTINCT c.creator_ref COLLATE "C") FILTER (WHERE EXISTS (
               SELECT FROM growth_analytics_events m WHERE m.type='module_used' AND m.scope='authorized'
                 AND m.creator_ref=c.creator_ref AND m.platform=c.platform AND m.channel_ref=c.channel_ref
                 AND m.module=c.module AND m.occurred_at BETWEEN c.ready_at AND $2
           )) AS executed_count
    FROM configured c
), accounts AS (
    SELECT count(DISTINCT creator_ref COLLATE "C") AS creators,
           count(DISTINCT channel_ref COLLATE "C") FILTER (WHERE platform='twitch') AS twitch_accounts,
           count(DISTINCT creator_ref COLLATE "C") FILTER (WHERE platform='twitch') AS twitch_creators,
           count(DISTINCT channel_ref COLLATE "C") FILTER (WHERE platform='kick') AS kick_accounts,
           count(DISTINCT creator_ref COLLATE "C") FILTER (WHERE platform='kick') AS kick_creators
    FROM authorized
), interest AS (
    SELECT count(*) AS started, count(*) FILTER (WHERE EXISTS (
        SELECT FROM growth_analytics_events v WHERE v.type='visit' AND v.anon_ref=r.anon_ref
          AND v.occurred_at BETWEEN $1 AND r.last_start
    )) AS visited_first
    FROM starts r
), cohort AS (
    SELECT (SELECT count(*) FROM signed) AS signups,
           count(DISTINCT s.creator_ref COLLATE "C") AS started_first
    FROM signed s JOIN growth_identity_links l USING (creator_ref) JOIN starts r USING (anon_ref)
    WHERE l.linked_at BETWEEN $3 AND $2 AND r.first_start <= s.signed_at
), retention AS (
    SELECT w.h, count(*) AS eligible, count(*) FILTER (WHERE EXISTS (
        SELECT FROM growth_enrollment_events d
        WHERE d.type='dashboard_return' AND d.creator_ref=s.creator_ref
          AND d.occurred_at >= s.signed_at + w.h * interval '1 hour'
          AND d.occurred_at < s.signed_at + (w.h+24) * interval '1 hour'
    )) AS returned
    FROM signed s CROSS JOIN (VALUES ($4::integer),($5::integer)) w(h)
    WHERE s.signed_at + (w.h+24) * interval '1 hour' <= $2
    GROUP BY w.h
)
SELECT i.started,i.visited_first,c.signups,c.started_first,a.creators,
       a.twitch_accounts,a.twitch_creators,a.kick_accounts,a.kick_creators,
       m.configured_count,m.executed_count,
       coalesce(d7.eligible,0),coalesce(d7.returned,0),coalesce(d30.eligible,0),coalesce(d30.returned,0)
FROM interest i CROSS JOIN cohort c CROSS JOIN accounts a CROSS JOIN milestones m
LEFT JOIN retention d7 ON d7.h=$4 LEFT JOIN retention d30 ON d30.h=$5`

func readEnrollment(ctx context.Context, tx rowQuerier, from, to time.Time, visitors int64) (enrollment, error) {
	out := enrollment{Visitors: visitors}
	out.D7.FromHourInclusive = 7 * 24
	out.D30.FromHourInclusive = 30 * 24
	twitch, kick := &out.Broadcasters.Twitch, &out.Broadcasters.Kick
	err := tx.QueryRow(ctx, enrollmentSQL, from, to, historyStart(to), out.D7.FromHourInclusive, out.D30.FromHourInclusive).Scan(
		&out.RegistrationStarts, &out.VisitorsStarted, &out.Signups, &out.SignupsAfterStart, &out.AuthorizedCreators,
		&twitch.Accounts, &twitch.Creators, &kick.Accounts, &kick.Creators,
		&out.FirstConfigurationCreators, &out.FirstExecutionCreators,
		&out.D7.Eligible, &out.D7.Returned, &out.D30.Eligible, &out.D30.Returned,
	)
	if err != nil {
		return enrollment{}, err
	}
	out.D7.finish(out.Signups)
	out.D30.finish(out.Signups)
	return out, nil
}
