-- Owner creator list, step 1: who is listed and in which order. $1 window
-- start and $2 end, both inclusive as in engagement.sql; $3 start of the
-- previous equal window, which ends just before $1; $4 row limit. Every
-- source is an analytics-visible view.
--
-- A linked creator is listed with current stream evidence (any observation,
-- attributed use or end, as in engagement.sql), current module use of any
-- scope including offline use, or activity in the previous window. Activity
-- is a successful module use or an enabled observation
-- (growth_creator_activity); a disabled or unknown observation or an end
-- alone is stream evidence, never activity. Most recently active first; a
-- creator with stream evidence but no activity in either window comes last.
WITH evidence AS (
    SELECT creator_ref,
           max(occurred_at) FILTER (WHERE occurred_at >= $1) AS used_at,
           NULL::timestamptz AS enabled_at,
           max(occurred_at) FILTER (WHERE occurred_at < $1) AS previous_at,
           NULL::timestamptz AS seen_at
    FROM growth_analytics_events
    WHERE type = 'module_used' AND creator_ref IS NOT NULL
      AND occurred_at >= $3 AND occurred_at <= $2
    GROUP BY creator_ref
    UNION ALL
    SELECT creator_ref, NULL,
           max(occurred_at) FILTER (WHERE bot_state = 'enabled' AND occurred_at >= $1),
           max(occurred_at) FILTER (WHERE bot_state = 'enabled' AND occurred_at < $1),
           max(occurred_at) FILTER (WHERE occurred_at >= $1)
    FROM growth_analytics_observations
    WHERE creator_ref IS NOT NULL AND stream_ref IS NOT NULL
      AND occurred_at >= $3 AND occurred_at <= $2
      AND (bot_state = 'enabled' OR occurred_at >= $1)
    GROUP BY creator_ref
    UNION ALL
    SELECT creator_ref, NULL, NULL, NULL, max(occurred_at)
    FROM growth_analytics_events
    WHERE type = 'stream_ended' AND creator_ref IS NOT NULL
      AND occurred_at >= $1 AND occurred_at <= $2
    GROUP BY creator_ref
), members AS (
    -- Every evidence row qualifies, so each grouped creator is listed.
    SELECT creator_ref, max(used_at) AS used_at, max(enabled_at) AS enabled_at,
           max(previous_at) AS previous_at,
           greatest(max(used_at), max(enabled_at), max(previous_at)) AS active_at,
           greatest(max(used_at), max(enabled_at), max(previous_at), max(seen_at)) AS seen_at
    FROM evidence
    GROUP BY creator_ref
)
SELECT creator_ref,
       used_at IS NOT NULL OR enabled_at IS NOT NULL AS active,
       previous_at IS NOT NULL AS previous,
       used_at IS NULL AND enabled_at IS NOT NULL AS enabled_only,
       active_at
FROM members
ORDER BY active_at DESC NULLS LAST, seen_at DESC, creator_ref COLLATE "C"
LIMIT $4
