-- Owner creator health, step 2: exactly one row per listed creator ($5), in
-- that order. $1 window start and $2 end, both inclusive; $3 start of the
-- previous window, which ends just before $1; $4 retained start; $6 the
-- module allowlist; $7 the earliest scanned evidence, which covers the
-- previous window, both 14-day lookbacks and the setup lookback. Every source
-- is an analytics-visible view, each evidence source is scanned once for the
-- listed creators, and only creator_ref leaves the statement as an ID.
--
-- Periods are current [$1,$2], previous [$3,$1), and before_paid and
-- before_cancel [event - 336 hours, event), never before $4. Each period has
-- its own stream identity and states, as in engagement.sql: a stream is
-- (creator, platform, channel, stream) with an attributed use, an
-- observation or an end in the period, and it is used, quiet_enabled,
-- disabled or unknown in that order. Uses and modules are stream-linked;
-- active also counts attributed offline use or an enabled observation.
--
-- Setup is the first allowlisted configuration in the current window. Its
-- first stream is the earliest stream on the configured account (creator,
-- platform, channel) whose known start (closed: end - duration; open: first
-- evidence) and first evidence are both at or after setup, so a stream that
-- was already running at setup never counts. The lookback before setup is
-- the longest accepted stream (604,800 seconds). A closed first stream keeps
-- its engagement state; an open one is used or pending.
WITH refs AS (
    SELECT creator_ref, n FROM unnest($5::text[]) WITH ORDINALITY AS r(creator_ref, n)
), signups AS (
    SELECT creator_ref, min(occurred_at) AS signup_at
    FROM growth_analytics_events
    WHERE type = 'signup' AND creator_ref = ANY($5::text[]) AND occurred_at >= $1 AND occurred_at <= $2
    GROUP BY creator_ref
), setups AS (
    SELECT DISTINCT ON (creator_ref) creator_ref, occurred_at AS setup_at, module AS setup_module, platform, channel_ref
    FROM growth_analytics_enrollment
    WHERE type = 'feature_configured' AND creator_ref = ANY($5::text[]) AND module = ANY($6::text[])
      AND occurred_at >= $1 AND occurred_at <= $2
    ORDER BY creator_ref, occurred_at, module COLLATE "C", platform COLLATE "C", channel_ref COLLATE "C"
), paid AS (
    -- The first observed payment, unless an earlier one is retained: it may
    -- still be a renewal of a subscription that began before collection.
    SELECT c.creator_ref, min(c.occurred_at) AS paid_at
    FROM growth_analytics_commercial c
    WHERE c.type = 'subscription_paid' AND c.creator_ref = ANY($5::text[])
      AND c.occurred_at >= $1 AND c.occurred_at <= $2
      AND NOT EXISTS (SELECT FROM growth_analytics_commercial p
                      WHERE p.type = 'subscription_paid' AND p.creator_ref = c.creator_ref
                        AND p.occurred_at >= $4 AND p.occurred_at < $1)
    GROUP BY c.creator_ref
), cancels AS (
    -- The latest canceling or ended signal; ended wins a tie.
    SELECT DISTINCT ON (creator_ref) creator_ref, occurred_at AS cancel_at, status AS cancel_status
    FROM growth_analytics_commercial
    WHERE type = 'subscription_state' AND status IN ('canceling', 'ended') AND creator_ref = ANY($5::text[])
      AND occurred_at >= $1 AND occurred_at <= $2
    ORDER BY creator_ref, occurred_at DESC, status = 'ended' DESC
), periods AS MATERIALIZED (
    -- The setup period keeps only the configured account's stream evidence.
    SELECT r.creator_ref, p.kind, greatest(p.lo, $4::timestamptz) AS lo, p.hi, p.inclusive,
           p.platform, p.channel_ref, p.module
    FROM refs r
    LEFT JOIN paid d ON d.creator_ref = r.creator_ref
    LEFT JOIN cancels c ON c.creator_ref = r.creator_ref
    LEFT JOIN setups t ON t.creator_ref = r.creator_ref
    CROSS JOIN LATERAL (VALUES
        ('current'::text, $1::timestamptz, $2::timestamptz, true, NULL::text, NULL::text, NULL::text),
        ('previous', $3::timestamptz, $1::timestamptz, false, NULL, NULL, NULL),
        ('before_paid', d.paid_at - interval '336 hours', d.paid_at, false, NULL, NULL, NULL),
        ('before_cancel', c.cancel_at - interval '336 hours', c.cancel_at, false, NULL, NULL, NULL),
        ('setup', t.setup_at - interval '604800 seconds', $2::timestamptz, true, t.platform, t.channel_ref, t.setup_module)
    ) AS p(kind, lo, hi, inclusive, platform, channel_ref, module)
    WHERE p.lo IS NOT NULL
), period_uses AS MATERIALIZED (
    -- Attributed uses of any scope, live or offline (stream_ref NULL), per
    -- period, stream and module.
    SELECT p.creator_ref, p.kind, u.platform, u.channel_ref, u.stream_ref, u.module,
           min(u.occurred_at) AS first_at, max(u.occurred_at) AS last_at,
           sum(u.activity_count)::bigint AS uses, bool_or(u.module = p.module) AS setup_use
    FROM (
        SELECT creator_ref, platform, channel_ref, stream_ref, module, occurred_at, activity_count
        FROM growth_analytics_events
        WHERE type = 'module_used' AND creator_ref = ANY($5::text[]) AND occurred_at >= $7 AND occurred_at <= $2
    ) u
    JOIN periods p ON p.creator_ref = u.creator_ref AND u.occurred_at >= p.lo AND u.occurred_at <= p.hi
                  AND (p.inclusive OR u.occurred_at < p.hi)
                  AND (p.platform IS NULL OR (u.stream_ref IS NOT NULL AND u.platform = p.platform
                                              AND u.channel_ref = p.channel_ref))
    GROUP BY 1, 2, 3, 4, 5, 6
), period_observed AS MATERIALIZED (
    SELECT p.creator_ref, p.kind, o.platform, o.channel_ref, o.stream_ref,
           min(o.occurred_at) AS first_at,
           max(o.occurred_at) FILTER (WHERE o.bot_state = 'enabled') AS enabled_at,
           bool_or(o.bot_state = 'disabled') AS disabled
    FROM (
        SELECT creator_ref, platform, channel_ref, stream_ref, occurred_at, bot_state
        FROM growth_analytics_observations
        WHERE creator_ref = ANY($5::text[]) AND occurred_at >= $7 AND occurred_at <= $2
    ) o
    JOIN periods p ON p.creator_ref = o.creator_ref AND o.occurred_at >= p.lo AND o.occurred_at <= p.hi
                  AND (p.inclusive OR o.occurred_at < p.hi)
                  AND (p.platform IS NULL OR (o.platform = p.platform AND o.channel_ref = p.channel_ref))
    GROUP BY 1, 2, 3, 4, 5
), period_ends AS MATERIALIZED (
    -- At most one end per platform, channel and stream (unique index).
    SELECT p.creator_ref, p.kind, e.platform, e.channel_ref, e.stream_ref, e.occurred_at AS ended_at,
           e.occurred_at - e.stream_seconds * interval '1 second' AS started_at
    FROM (
        SELECT creator_ref, platform, channel_ref, stream_ref, occurred_at, stream_seconds
        FROM growth_analytics_events
        WHERE type = 'stream_ended' AND creator_ref = ANY($5::text[]) AND occurred_at >= $7 AND occurred_at <= $2
    ) e
    JOIN periods p ON p.creator_ref = e.creator_ref AND e.occurred_at >= p.lo AND e.occurred_at <= p.hi
                  AND (p.inclusive OR e.occurred_at < p.hi)
                  AND (p.platform IS NULL OR (e.platform = p.platform AND e.channel_ref = p.channel_ref))
), period_streams AS MATERIALIZED (
    SELECT creator_ref, kind, platform, channel_ref, stream_ref,
           min(first_at) AS first_at, sum(uses)::bigint AS uses, bool_or(enabled) AS enabled,
           bool_or(disabled) AS disabled, max(ended_at) AS ended_at,
           CASE WHEN max(ended_at) IS NOT NULL THEN max(started_at) ELSE min(first_at) END AS start_at,
           coalesce(bool_or(setup_use), false) AS setup_used
    FROM (
        SELECT creator_ref, kind, platform, channel_ref, stream_ref, first_at, uses, false AS enabled,
               false AS disabled, NULL::timestamptz AS ended_at, NULL::timestamptz AS started_at, setup_use
        FROM period_uses
        WHERE stream_ref IS NOT NULL
        UNION ALL
        SELECT creator_ref, kind, platform, channel_ref, stream_ref, first_at, 0, enabled_at IS NOT NULL,
               disabled, NULL, NULL, false
        FROM period_observed
        UNION ALL
        SELECT creator_ref, kind, platform, channel_ref, stream_ref, ended_at, 0, false, false,
               ended_at, started_at, false
        FROM period_ends
    ) evidence
    GROUP BY 1, 2, 3, 4, 5
), period_states AS (
    SELECT creator_ref, kind, count(*) AS streams,
           count(*) FILTER (WHERE uses > 0) AS used,
           count(*) FILTER (WHERE uses = 0 AND enabled) AS quiet_enabled,
           count(*) FILTER (WHERE uses = 0 AND NOT enabled AND disabled) AS disabled,
           count(*) FILTER (WHERE uses = 0 AND NOT enabled AND NOT disabled) AS unknown,
           sum(uses)::bigint AS uses
    FROM period_streams
    WHERE kind <> 'setup'
    GROUP BY creator_ref, kind
), period_modules AS (
    -- Each period_uses row with a stream is one stream and module.
    SELECT creator_ref, kind, module, sum(uses)::bigint AS uses, count(*) AS streams
    FROM period_uses
    WHERE stream_ref IS NOT NULL AND kind <> 'setup'
    GROUP BY creator_ref, kind, module
), period_maps AS (
    SELECT creator_ref, kind, jsonb_object_agg(module, uses) AS modules
    FROM period_modules
    GROUP BY creator_ref, kind
), period_activity AS (
    SELECT creator_ref, kind, max(at) AS last_at
    FROM (
        SELECT creator_ref, kind, last_at AS at FROM period_uses WHERE kind <> 'setup'
        UNION ALL
        SELECT creator_ref, kind, enabled_at FROM period_observed WHERE kind <> 'setup' AND enabled_at IS NOT NULL
    ) activity
    GROUP BY creator_ref, kind
), period_figures AS (
    SELECT p.creator_ref, p.kind, a.last_at,
           jsonb_build_object(
               'streams', coalesce(s.streams, 0), 'used', coalesce(s.used, 0),
               'quiet_enabled', coalesce(s.quiet_enabled, 0), 'disabled', coalesce(s.disabled, 0),
               'unknown', coalesce(s.unknown, 0), 'uses', coalesce(s.uses, 0),
               'modules', coalesce(m.modules, '{}'::jsonb), 'active', a.last_at IS NOT NULL) AS figures
    FROM periods p
    LEFT JOIN period_states s ON s.creator_ref = p.creator_ref AND s.kind = p.kind
    LEFT JOIN period_maps m ON m.creator_ref = p.creator_ref AND m.kind = p.kind
    LEFT JOIN period_activity a ON a.creator_ref = p.creator_ref AND a.kind = p.kind
    WHERE p.kind <> 'setup'
), lost AS (
    -- Used on at least two previous streams, on no current stream, with at
    -- least two current streams.
    SELECT b.creator_ref, array_agg(b.module ORDER BY b.module COLLATE "C") AS modules
    FROM period_modules b
    JOIN period_states n ON n.creator_ref = b.creator_ref AND n.kind = 'current' AND n.streams >= 2
    LEFT JOIN period_modules c ON c.creator_ref = b.creator_ref AND c.kind = 'current' AND c.module = b.module
    WHERE b.kind = 'previous' AND b.streams >= 2 AND c.module IS NULL
    GROUP BY b.creator_ref
), first_streams AS (
    SELECT DISTINCT ON (s.creator_ref) s.creator_ref, s.start_at, s.setup_used,
           CASE WHEN s.uses > 0 THEN 'used'
                WHEN s.ended_at IS NULL THEN 'pending'
                WHEN s.enabled THEN 'quiet_enabled'
                WHEN s.disabled THEN 'disabled'
                ELSE 'unknown' END AS state
    FROM period_streams s
    JOIN setups t ON t.creator_ref = s.creator_ref
    WHERE s.kind = 'setup' AND s.first_at >= t.setup_at AND s.start_at >= t.setup_at
    ORDER BY s.creator_ref, s.start_at, s.platform COLLATE "C", s.channel_ref COLLATE "C", s.stream_ref COLLATE "C"
)
SELECT r.creator_ref, cur.figures, prev.figures, greatest(cur.last_at, prev.last_at),
       t.setup_at, t.setup_module, f.start_at,
       CASE WHEN t.creator_ref IS NULL THEN 'no_setup' ELSE coalesce(f.state, 'waiting') END,
       coalesce(f.setup_used, false), coalesce(l.modules, '{}'::text[]),
       g.signup_at, d.paid_at, c.cancel_at, c.cancel_status, bp.figures, bc.figures
FROM refs r
LEFT JOIN period_figures cur ON cur.creator_ref = r.creator_ref AND cur.kind = 'current'
LEFT JOIN period_figures prev ON prev.creator_ref = r.creator_ref AND prev.kind = 'previous'
LEFT JOIN period_figures bp ON bp.creator_ref = r.creator_ref AND bp.kind = 'before_paid'
LEFT JOIN period_figures bc ON bc.creator_ref = r.creator_ref AND bc.kind = 'before_cancel'
LEFT JOIN setups t ON t.creator_ref = r.creator_ref
LEFT JOIN first_streams f ON f.creator_ref = r.creator_ref
LEFT JOIN lost l ON l.creator_ref = r.creator_ref
LEFT JOIN signups g ON g.creator_ref = r.creator_ref
LEFT JOIN paid d ON d.creator_ref = r.creator_ref
LEFT JOIN cancels c ON c.creator_ref = r.creator_ref
ORDER BY r.n
