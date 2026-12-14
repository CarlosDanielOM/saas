-- $1 window start, $2 report end, $3 retained start.
-- The cohort is every creator whose first retained signup is in the window.
-- Every milestone is bounded by the report end. A use is an authorized,
-- creator-linked module_used row. Stages, first modules, plans, breadth,
-- journeys and features stay module uses; only day returns also accept an
-- observed live stream with the bot enabled. Creator-keyed lookups on base tables
-- inherit the cohort's analytics filter, as in the enrollment summary.
-- The result is one row of bounded aggregates; per-creator facts stay here.
WITH signed AS (
    SELECT creator_ref, min(occurred_at) AS signed_at
    FROM growth_analytics_events
    WHERE type='signup' AND occurred_at BETWEEN $3 AND $2
    GROUP BY creator_ref HAVING min(occurred_at) >= $1
), visitors AS (
    SELECT anon_ref, min(occurred_at) AS first_visit
    FROM growth_analytics_events
    WHERE type='visit' AND occurred_at BETWEEN $1 AND $2
    GROUP BY anon_ref
), touches AS (
    -- One conversion per creator, from the earliest in-window visit by any
    -- linked visitor at or before signup. Other linked visitors stay open.
    SELECT DISTINCT ON (s.creator_ref) v.anon_ref, s.signed_at
    FROM signed s
    JOIN growth_identity_links l ON l.creator_ref=s.creator_ref AND l.linked_at BETWEEN $3 AND $2
    JOIN visitors v ON v.anon_ref=l.anon_ref AND v.first_visit <= s.signed_at
    ORDER BY s.creator_ref, v.first_visit, v.anon_ref COLLATE "C"
), used AS (
    -- One row per account, module and UTC date. Every cohort use falls in
    -- the window, so this is a single bounded range scan.
    SELECT u.creator_ref, u.module, u.platform, u.channel_ref,
           (u.occurred_at AT TIME ZONE 'UTC')::date AS used_on,
           min(u.occurred_at) AS first_at, max(u.occurred_at) AS last_at
    FROM signed s JOIN growth_events u ON u.creator_ref=s.creator_ref AND u.occurred_at >= s.signed_at
    WHERE u.type='module_used' AND u.scope='authorized' AND u.occurred_at BETWEEN $1 AND $2
    GROUP BY 1,2,3,4,5
), module_days AS (
    SELECT creator_ref, module, min(first_at) AS first_at,
           row_number() OVER (PARTITION BY creator_ref COLLATE "C", module ORDER BY used_on) AS nth
    FROM used GROUP BY creator_ref, module, used_on
), firsts AS (
    -- First use of each module and its first use on a later UTC date. Ord
    -- orders a creator's modules by first use, then by name for ties.
    SELECT creator_ref, module,
           min(first_at) FILTER (WHERE nth=1) AS first_at,
           min(first_at) FILTER (WHERE nth=2) AS again_at,
           row_number() OVER (PARTITION BY creator_ref COLLATE "C"
                              ORDER BY min(first_at) FILTER (WHERE nth=1), module COLLATE "C") AS ord
    FROM module_days WHERE nth <= 2
    GROUP BY creator_ref, module
), creator_days AS (
    SELECT creator_ref, min(first_at) AS first_at,
           row_number() OVER (PARTITION BY creator_ref COLLATE "C" ORDER BY used_on) AS nth
    FROM used GROUP BY creator_ref, used_on
), milestones AS (
    -- Accounts are reduced to the creator. Only broadcaster grants count;
    -- a save need not follow, precede or match the authorization.
    SELECT s.creator_ref, s.signed_at, a.first_at AS authorized_at, c.first_at AS configured_at,
           f.first_at AS activated_at, f.module AS first_module, r.first_at AS repeated_at,
           x.first_at AS expanded_at, x.module AS second_module
    FROM signed s
    LEFT JOIN firsts f ON f.creator_ref=s.creator_ref AND f.ord=1
    LEFT JOIN firsts x ON x.creator_ref=s.creator_ref AND x.ord=2
    LEFT JOIN creator_days r ON r.creator_ref=s.creator_ref AND r.nth=2
    LEFT JOIN LATERAL (
        SELECT min(e.occurred_at) AS first_at FROM growth_enrollment_events e
        WHERE e.creator_ref=s.creator_ref AND e.type='account_authorized' AND e.account_role='broadcaster'
          AND e.occurred_at BETWEEN s.signed_at AND $2
    ) a ON true
    LEFT JOIN LATERAL (
        SELECT min(e.occurred_at) AS first_at FROM growth_enrollment_events e
        WHERE e.creator_ref=s.creator_ref AND e.type='feature_configured'
          AND e.occurred_at BETWEEN s.signed_at AND $2
    ) c ON true
), paths AS (
    -- Registration starts from visitors; the other stages from creators.
    SELECT 'registration' AS stage, v.first_visit AS start_at, t.signed_at AS done_at
    FROM visitors v LEFT JOIN touches t USING (anon_ref)
    UNION ALL SELECT 'authorization', signed_at, authorized_at FROM milestones
    UNION ALL SELECT 'configuration', signed_at, configured_at FROM milestones
    UNION ALL SELECT 'activation', signed_at, activated_at FROM milestones
    UNION ALL SELECT 'repeat', activated_at, repeated_at FROM milestones WHERE activated_at IS NOT NULL
    UNION ALL SELECT 'expansion', activated_at, expanded_at FROM milestones WHERE activated_at IS NOT NULL
), bounded AS (
    -- Only bases whose whole duration has elapsed, and completions strictly
    -- within it. Hours avoid any session time zone or DST arithmetic.
    SELECT p.stage, d.label,
           count(*) FILTER (WHERE p.start_at + d.span <= $2) AS eligible,
           count(*) FILTER (WHERE p.start_at + d.span <= $2 AND p.done_at < p.start_at + d.span) AS converted
    FROM paths p CROSS JOIN (VALUES ('h1', interval '1 hour'), ('h24', interval '24 hours'),
                                    ('d7', interval '168 hours')) d(label, span)
    GROUP BY p.stage, d.label
), stages AS (
    SELECT jsonb_agg(jsonb_build_object('stage', s.stage, 'base', s.base, 'completed', s.completed,
               'median_seconds', s.median, 'p90_seconds', s.p90) || b.rates) AS items
    FROM (
        SELECT stage, count(*) AS base, count(done_at) AS completed,
               percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM done_at-start_at)::float8) AS median,
               percentile_cont(0.9) WITHIN GROUP (ORDER BY extract(epoch FROM done_at-start_at)::float8) AS p90
        FROM paths GROUP BY stage
    ) s JOIN (
        SELECT stage, jsonb_object_agg(label, jsonb_build_object('eligible', eligible, 'converted', converted)) AS rates
        FROM bounded GROUP BY stage
    ) b USING (stage)
), first_day AS (
    -- First-day groups need a complete 24 hours after signup. The plan is
    -- the one recorded on the first use itself; missing stays unknown.
    SELECT m.creator_ref,
           to_char(date_trunc('week', m.signed_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD') AS week,
           m.signed_at + interval '24 hours' <= $2 AS mature,
           CASE WHEN m.activated_at < m.signed_at + interval '24 hours' THEN m.first_module ELSE 'none' END AS module,
           coalesce(p.plan, 'unknown') AS plan,
           CASE WHEN coalesce(b.modules, 0) >= 3 THEN '3+' ELSE coalesce(b.modules, 0)::text END AS breadth
    FROM milestones m
    LEFT JOIN (
        SELECT f.creator_ref, count(*) AS modules
        FROM firsts f JOIN signed s USING (creator_ref)
        WHERE f.first_at < s.signed_at + interval '24 hours'
        GROUP BY f.creator_ref
    ) b USING (creator_ref)
    LEFT JOIN LATERAL (
        SELECT e.plan_at_use AS plan FROM growth_events e
        WHERE m.activated_at < m.signed_at + interval '24 hours' AND m.signed_at + interval '24 hours' <= $2
          AND e.type='module_used' AND e.scope='authorized' AND e.creator_ref=m.creator_ref
          AND e.occurred_at=m.activated_at AND e.module=m.first_module
        ORDER BY e.plan_at_use IS NULL, e.event_id
        LIMIT 1
    ) p ON true
), memberships AS (
    SELECT d.creator_ref, g.kind, g.key
    FROM first_day d CROSS JOIN LATERAL (VALUES
        ('weeks', d.week),
        ('first_modules', CASE WHEN d.mature THEN d.module END),
        ('plans', CASE WHEN d.mature THEN d.plan END),
        ('breadth', CASE WHEN d.mature THEN d.breadth END)
    ) g(kind, key)
    WHERE g.key IS NOT NULL
), day_returns AS (
    -- Closed windows only: [n, n+1) days after signup. Each probe stops at
    -- the first use or enabled observation through a creator/time index.
    SELECT s.creator_ref, w.n, s.signed_at + (w.n+1) * interval '24 hours' <= $2 AS eligible,
           CASE WHEN s.signed_at + (w.n+1) * interval '24 hours' <= $2 THEN EXISTS (
               SELECT FROM growth_events e
               WHERE e.type='module_used' AND e.creator_ref=s.creator_ref
                 AND e.occurred_at >= s.signed_at + w.n * interval '24 hours'
                 AND e.occurred_at < s.signed_at + (w.n+1) * interval '24 hours'
           ) OR EXISTS (
               SELECT FROM growth_stream_observations o
               WHERE o.bot_state='enabled' AND o.creator_ref=s.creator_ref
                 AND o.occurred_at >= s.signed_at + w.n * interval '24 hours'
                 AND o.occurred_at < s.signed_at + (w.n+1) * interval '24 hours'
           ) ELSE false END AS returned
    FROM signed s CROSS JOIN (VALUES (1),(7),(14),(30),(60),(90)) w(n)
), retained AS (
    SELECT g.kind, g.key, r.n, count(*) AS creators,
           count(*) FILTER (WHERE r.eligible) AS eligible, count(*) FILTER (WHERE r.returned) AS returned
    FROM memberships g JOIN day_returns r USING (creator_ref)
    GROUP BY g.kind, g.key, r.n
), segments AS (
    SELECT kind, jsonb_agg(rates || jsonb_build_object('key', key, 'creators', creators) ORDER BY key COLLATE "C") AS items
    FROM (
        SELECT kind, key, max(creators) AS creators,
               jsonb_object_agg('d' || n, jsonb_build_object('eligible', eligible, 'converted', returned)) AS rates
        FROM retained GROUP BY kind, key
    ) k
    GROUP BY kind
), configured AS (
    SELECT e.creator_ref, e.module, e.platform, e.channel_ref, min(e.occurred_at) AS configured_at
    FROM signed s JOIN growth_enrollment_events e ON e.creator_ref=s.creator_ref AND e.occurred_at >= s.signed_at
    WHERE e.type='feature_configured' AND e.occurred_at BETWEEN $1 AND $2
    GROUP BY 1,2,3,4
), accounts AS (
    SELECT creator_ref, module, platform, channel_ref, max(last_at) AS last_at
    FROM used GROUP BY 1,2,3,4
), setups AS (
    -- A save is used once the same account later runs that module. One
    -- matching account is enough for a creator with several.
    SELECT c.creator_ref, c.module, coalesce(bool_or(a.last_at >= c.configured_at), false) AS ran
    FROM configured c LEFT JOIN accounts a USING (creator_ref, module, platform, channel_ref)
    GROUP BY c.creator_ref, c.module
), payers AS (
    SELECT o.creator_ref, min(o.occurred_at) AS paid_at
    FROM signed s JOIN growth_commercial_events o ON o.creator_ref=s.creator_ref
    WHERE o.type='subscription_paid' AND o.occurred_at BETWEEN $3 AND $2
    GROUP BY o.creator_ref
), features AS (
    -- Abandonment and payment need a complete 7 days after the module's
    -- first use. Payment excludes creators who had already paid before it.
    SELECT coalesce(f.module, c.module) AS module,
           count(*) FILTER (WHERE f.ord=1) AS first_count,
           count(*) FILTER (WHERE f.ord=2) AS second_count,
           count(c.creator_ref) AS configured,
           count(*) FILTER (WHERE NOT c.ran) AS never_used,
           count(f.creator_ref) AS used,
           count(*) FILTER (WHERE f.first_at + interval '168 hours' <= $2) AS abandon_base,
           count(*) FILTER (WHERE f.first_at + interval '168 hours' <= $2
                              AND (f.again_at IS NULL OR f.again_at >= f.first_at + interval '168 hours')) AS abandoned,
           count(*) FILTER (WHERE f.first_at + interval '168 hours' <= $2
                              AND (p.paid_at IS NULL OR p.paid_at >= f.first_at)) AS paid_base,
           count(*) FILTER (WHERE f.first_at + interval '168 hours' <= $2
                              AND p.paid_at >= f.first_at AND p.paid_at < f.first_at + interval '168 hours') AS paid
    FROM firsts f
    FULL JOIN setups c ON c.creator_ref=f.creator_ref AND c.module=f.module
    LEFT JOIN payers p ON p.creator_ref=f.creator_ref
    GROUP BY 1
)
SELECT (SELECT count(*) FROM signed),
       coalesce((SELECT items FROM stages), '[]'::jsonb),
       coalesce((SELECT items FROM segments WHERE kind='weeks'), '[]'::jsonb),
       coalesce((SELECT items FROM segments WHERE kind='first_modules'), '[]'::jsonb),
       coalesce((SELECT items FROM segments WHERE kind='plans'), '[]'::jsonb),
       coalesce((SELECT items FROM segments WHERE kind='breadth'), '[]'::jsonb),
       coalesce((SELECT jsonb_agg(jsonb_build_object('first', from_module, 'second', to_module, 'creators', creators)
                        ORDER BY creators DESC, from_module COLLATE "C", to_module COLLATE "C")
                 FROM (SELECT first_module AS from_module, coalesce(second_module, 'none') AS to_module, count(*) AS creators
                       FROM milestones WHERE first_module IS NOT NULL GROUP BY 1, 2) j), '[]'::jsonb),
       coalesce((SELECT jsonb_agg(jsonb_build_object('module', module, 'first', first_count, 'second', second_count,
                            'configured', configured, 'never_used', never_used, 'used', used,
                            'abandoned', jsonb_build_object('eligible', abandon_base, 'converted', abandoned),
                            'paid', jsonb_build_object('eligible', paid_base, 'converted', paid))
                        ORDER BY module COLLATE "C")
                 FROM features), '[]'::jsonb)
