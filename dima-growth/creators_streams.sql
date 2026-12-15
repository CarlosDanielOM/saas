-- Owner creator list, step 2. creators.go appends this to the CTEs of
-- engagement.sql, whose four scans it limits to the listed creators ($3),
-- so stream states, clipped and unioned closed seconds and episodes come from
-- the engagement definitions themselves. One row per listed creator, in $3
-- order. Only the 'all' group counts: a simulcast is one span and one
-- episode. Uses and modules include offline use; live modules only
-- stream-linked use. Credits and costs are this window's visible commercial
-- usage observations; a cost is the measured subtotal, NULL when none was
-- recorded, and missing counts usage rows without one.
, creator_states AS (
    SELECT creator_ref, count(*) AS streams,
           count(*) FILTER (WHERE state = 'used') AS used,
           count(*) FILTER (WHERE state = 'quiet_enabled') AS quiet_enabled,
           count(*) FILTER (WHERE state = 'disabled') AS disabled,
           count(*) FILTER (WHERE state = 'unknown') AS unknown
    FROM streams
    GROUP BY creator_ref
), creator_seconds AS (
    SELECT creator_ref, sum(extract(epoch FROM hi - lo)) AS seconds
    FROM merged
    WHERE grp = 'all' AND kind = 'closed'
    GROUP BY creator_ref
), creator_streaks AS (
    SELECT creator_ref, max(n) AS longest
    FROM (SELECT creator_ref, count(*) AS n FROM sequenced WHERE grp = 'all' AND used GROUP BY creator_ref, run) runs
    GROUP BY creator_ref
), creator_modules AS (
    SELECT creator_ref, module, sum(uses)::bigint AS uses,
           coalesce(sum(uses) FILTER (WHERE stream_ref IS NOT NULL), 0)::bigint AS live
    FROM module_rows
    GROUP BY creator_ref, module
), creator_uses AS (
    SELECT creator_ref, sum(uses)::bigint AS uses,
           jsonb_object_agg(module, uses) FILTER (WHERE uses > 0) AS modules,
           jsonb_object_agg(module, live) FILTER (WHERE live > 0) AS live_modules
    FROM creator_modules
    GROUP BY creator_ref
), creator_credits AS (
    SELECT creator_ref, sum(credits)::bigint AS credits,
           (sum(cost_nanos) / 1000000000)::float8 AS cost_usd,
           count(*) - count(cost_nanos) AS missing_costs
    FROM growth_analytics_commercial
    WHERE type = 'usage' AND occurred_at >= $1 AND occurred_at <= $2 AND creator_ref = ANY($3::text[])
    GROUP BY creator_ref
)
SELECT r.creator_ref,
       coalesce(s.streams, 0), coalesce(s.used, 0), coalesce(s.quiet_enabled, 0),
       coalesce(s.disabled, 0), coalesce(s.unknown, 0),
       coalesce(t.seconds, 0)::float8, coalesce(k.longest, 0),
       coalesce(u.uses, 0), coalesce(u.modules, '{}'::jsonb), coalesce(u.live_modules, '{}'::jsonb),
       coalesce(c.credits, 0), c.cost_usd, coalesce(c.missing_costs, 0)
FROM unnest($3::text[]) WITH ORDINALITY AS r(creator_ref, n)
LEFT JOIN creator_states s USING (creator_ref)
LEFT JOIN creator_seconds t USING (creator_ref)
LEFT JOIN creator_streaks k USING (creator_ref)
LEFT JOIN creator_uses u USING (creator_ref)
LEFT JOIN creator_credits c USING (creator_ref)
ORDER BY r.n
