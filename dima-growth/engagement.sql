-- Owner stream engagement. $1 window start, $2 window end, both inclusive.
-- The creator marker on each of the four scans becomes a creator_ref filter
-- on the third parameter for one creator and is removed for the aggregate,
-- so each scan keeps its own index (engagement.go). Every source is an
-- analytics-visible view, each is scanned once, and only aggregates leave
-- the statement: no refs, IDs or per-creator rows. The owner creator list
-- reuses these CTEs for its listed creators (see the projection marker).
--
-- A stream is (creator, platform, channel, stream) with an in-window
-- observation, attributed use or end. Its state is used, quiet_enabled,
-- disabled or unknown in that order. A closed stream has its end in the
-- window and spans [max(end - stream_seconds, $1), end]. Hours are the union
-- of closed spans per creator, so a simulcast counts once. Episodes merge a
-- creator's overlapping broadcasts (closed span, else first to last in-window
-- evidence) and order the streak and next-broadcast metrics. Metric rows are
-- quantities and never create a stream or a use.
WITH ends AS MATERIALIZED (
    -- At most one end per platform, channel and stream (growth_stream_end_once).
    SELECT creator_ref, platform, channel_ref, stream_ref, occurred_at AS ended_at,
           occurred_at - stream_seconds * interval '1 second' AS started_at,
           greatest(occurred_at - stream_seconds * interval '1 second', $1::timestamptz) AS lo
    FROM growth_analytics_events
    WHERE type = 'stream_ended' AND creator_ref IS NOT NULL
      AND occurred_at >= $1 AND occurred_at <= $2 {{creator}}
), module_rows AS MATERIALIZED (
    -- Attributed uses in any scope, live or offline (stream_ref NULL). A use
    -- is timed only inside its own stream's clipped closed span.
    SELECT u.creator_ref, u.platform, u.channel_ref, u.stream_ref, u.module,
           u.moderation_action AS action, u.moderation_reason AS reason, u.initiator,
           min(u.occurred_at) AS first_at, max(u.occurred_at) AS last_at,
           sum(u.activity_count)::bigint AS uses,
           coalesce(sum(u.activity_count) FILTER (WHERE u.occurred_at >= e.lo AND u.occurred_at <= e.ended_at), 0)::bigint AS timed,
           coalesce(sum(u.tts_characters), 0)::bigint AS characters,
           coalesce(sum(u.credits_spent), 0)::bigint AS credits
    FROM (
        SELECT creator_ref, platform, channel_ref, stream_ref, module, moderation_action, moderation_reason,
               initiator, occurred_at, activity_count, tts_characters, credits_spent
        FROM growth_analytics_events
        WHERE type = 'module_used' AND creator_ref IS NOT NULL
          AND occurred_at >= $1 AND occurred_at <= $2 {{creator}}
    ) u
    LEFT JOIN ends e ON e.stream_ref = u.stream_ref AND e.channel_ref = u.channel_ref
                    AND e.platform = u.platform AND e.creator_ref = u.creator_ref
    GROUP BY 1, 2, 3, 4, 5, 6, 7, 8
), stream_modules AS MATERIALIZED (
    SELECT creator_ref, platform, channel_ref, stream_ref, module,
           min(first_at) AS first_at, max(last_at) AS last_at,
           sum(uses)::bigint AS uses, sum(timed)::bigint AS timed
    FROM module_rows
    WHERE stream_ref IS NOT NULL
    GROUP BY 1, 2, 3, 4, 5
), observed AS MATERIALIZED (
    SELECT creator_ref, platform, channel_ref, stream_ref,
           min(occurred_at) AS first_at, max(occurred_at) AS last_at,
           bool_or(bot_state = 'enabled') AS enabled, bool_or(bot_state = 'disabled') AS disabled
    FROM growth_analytics_observations
    WHERE creator_ref IS NOT NULL AND stream_ref IS NOT NULL
      AND occurred_at >= $1 AND occurred_at <= $2 {{creator}}
    GROUP BY 1, 2, 3, 4
), streams AS MATERIALIZED (
    SELECT creator_ref, platform, channel_ref, stream_ref,
           min(first_at) AS first_at, sum(uses)::bigint AS uses, sum(timed)::bigint AS timed,
           bool_or(enabled) AS enabled, max(ended_at) AS ended_at, max(lo) AS lo,
           CASE WHEN max(ended_at) IS NOT NULL THEN max(lo) ELSE min(first_at) END AS episode_lo,
           CASE WHEN max(ended_at) IS NOT NULL THEN max(ended_at) ELSE max(last_at) END AS episode_hi,
           CASE WHEN sum(uses) > 0 THEN 'used'
                WHEN bool_or(enabled) THEN 'quiet_enabled'
                WHEN bool_or(disabled) THEN 'disabled'
                ELSE 'unknown' END AS state
    FROM (
        SELECT creator_ref, platform, channel_ref, stream_ref, min(first_at) AS first_at, max(last_at) AS last_at,
               sum(uses)::bigint AS uses, sum(timed)::bigint AS timed, false AS enabled, false AS disabled,
               NULL::timestamptz AS ended_at, NULL::timestamptz AS lo
        FROM stream_modules
        GROUP BY 1, 2, 3, 4
        UNION ALL
        SELECT creator_ref, platform, channel_ref, stream_ref, first_at, last_at, 0, 0, enabled, disabled, NULL, NULL
        FROM observed
        UNION ALL
        SELECT creator_ref, platform, channel_ref, stream_ref, ended_at, ended_at, 0, 0, false, false, ended_at, lo
        FROM ends
    ) evidence
    GROUP BY 1, 2, 3, 4
), grouped AS MATERIALIZED (
    -- Each stream counts once in the total and once in its own platform.
    SELECT g.grp, s.*
    FROM streams s CROSS JOIN LATERAL (VALUES ('all'::text), (s.platform)) AS g(grp)
), totals AS (
    SELECT grp,
           count(DISTINCT creator_ref COLLATE "C") AS creators,
           count(DISTINCT platform COLLATE "C" || ':' || channel_ref) AS channels,
           count(*) AS streams,
           count(ended_at) AS closed,
           count(*) FILTER (WHERE state = 'used') AS used,
           count(*) FILTER (WHERE state = 'quiet_enabled') AS quiet_enabled,
           count(*) FILTER (WHERE state = 'disabled') AS disabled,
           count(*) FILTER (WHERE state = 'unknown') AS unknown,
           count(*) FILTER (WHERE enabled) AS enabled,
           sum(uses)::bigint AS uses,
           sum(timed)::bigint AS timed_uses
    FROM grouped
    GROUP BY grp
), breadth AS (
    SELECT g.grp, count(DISTINCT m.module COLLATE "C") AS modules
    FROM stream_modules m CROSS JOIN LATERAL (VALUES ('all'::text), (m.platform)) AS g(grp)
    GROUP BY g.grp
), episode_starts AS (
    -- Touching or overlapping broadcasts of one creator form one episode.
    SELECT grp, creator_ref, state = 'used' AS used, episode_lo, episode_hi, platform, channel_ref, stream_ref,
           CASE WHEN episode_lo <= max(episode_hi) OVER (
                    PARTITION BY grp, creator_ref COLLATE "C"
                    ORDER BY episode_lo, episode_hi, platform COLLATE "C", channel_ref COLLATE "C", stream_ref COLLATE "C"
                    ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING)
                THEN 0 ELSE 1 END AS opens
    FROM grouped
), episodes AS (
    -- Episode numbers ascend in time from 1 without gaps per creator.
    SELECT grp, creator_ref, episode, bool_or(used) AS used
    FROM (
        SELECT grp, creator_ref, used,
               sum(opens) OVER (
                   PARTITION BY grp, creator_ref COLLATE "C"
                   ORDER BY episode_lo, episode_hi, platform COLLATE "C", channel_ref COLLATE "C", stream_ref COLLATE "C"
                   ROWS UNBOUNDED PRECEDING) AS episode
        FROM episode_starts
    ) numbered
    GROUP BY grp, creator_ref, episode
), sequenced AS MATERIALIZED (
    -- Consecutive used episodes share episode - rank among used episodes.
    SELECT grp, creator_ref, used,
           lead(used) OVER (PARTITION BY grp, creator_ref COLLATE "C" ORDER BY episode) AS next_used,
           episode - row_number() OVER (PARTITION BY grp, creator_ref COLLATE "C", used ORDER BY episode) AS run
    FROM episodes
), repeats AS (
    SELECT grp, count(*) FILTER (WHERE used_episodes >= 2) AS repeated,
           sum(pairs)::bigint AS pairs, sum(returned)::bigint AS returned
    FROM (
        SELECT grp, creator_ref,
               count(*) FILTER (WHERE used) AS used_episodes,
               count(*) FILTER (WHERE used AND next_used IS NOT NULL) AS pairs,
               count(*) FILTER (WHERE used AND next_used) AS returned
        FROM sequenced
        GROUP BY grp, creator_ref
    ) per_creator
    GROUP BY grp
), streaks AS (
    SELECT grp, max(n) AS longest
    FROM (SELECT grp, count(*) AS n FROM sequenced WHERE used GROUP BY grp, creator_ref, run) runs
    GROUP BY grp
), spans AS (
    SELECT grp, kind, creator_ref, lo, ended_at AS hi
    FROM grouped CROSS JOIN LATERAL (VALUES ('closed'::text),
        (CASE WHEN state IN ('used', 'quiet_enabled') THEN 'covered' END)) AS k(kind)
    WHERE ended_at IS NOT NULL AND kind IS NOT NULL
), span_starts AS (
    SELECT grp, kind, creator_ref, lo, hi,
           CASE WHEN lo <= max(hi) OVER (
                    PARTITION BY grp, kind, creator_ref COLLATE "C" ORDER BY lo, hi
                    ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING)
                THEN 0 ELSE 1 END AS opens
    FROM spans
), merged AS MATERIALIZED (
    -- Disjoint spans per creator; summing them never double counts an hour.
    -- creator_ref is a group key, kept for the per-creator owner list.
    SELECT grp, kind, creator_ref, min(lo) AS lo, max(hi) AS hi
    FROM (
        SELECT grp, kind, creator_ref, lo, hi,
               sum(opens) OVER (PARTITION BY grp, kind, creator_ref COLLATE "C" ORDER BY lo, hi
                                RANGE UNBOUNDED PRECEDING) AS island
        FROM span_starts
    ) numbered
    GROUP BY grp, kind, creator_ref, island
), timing AS (
    SELECT grp,
           coalesce(sum(extract(epoch FROM hi - lo)) FILTER (WHERE kind = 'closed'), 0) AS seconds,
           coalesce(sum(extract(epoch FROM hi - lo)) FILTER (WHERE kind = 'covered'), 0) AS covered
    FROM merged
    GROUP BY grp
), depth AS (
    SELECT count(*) FILTER (WHERE n = 1) AS exploring,
           count(*) FILTER (WHERE n BETWEEN 2 AND 3) AS adopting,
           count(*) FILTER (WHERE n BETWEEN 4 AND 5) AS integrated,
           count(*) FILTER (WHERE n >= 6) AS power
    FROM (SELECT creator_ref, count(DISTINCT module COLLATE "C") AS n FROM stream_modules GROUP BY creator_ref) c
), active AS (
    -- Same membership as growth_creator_activity, without a second scan.
    SELECT count(*) AS creators, count(*) FILTER (WHERE module_use) AS module_creators
    FROM (
        SELECT creator_ref, bool_or(module_use) AS module_use
        FROM (SELECT creator_ref, true AS module_use FROM module_rows
              UNION ALL
              SELECT creator_ref, false FROM observed WHERE enabled) a
        GROUP BY creator_ref
    ) c
), module_totals AS (
    SELECT module, sum(uses)::bigint AS uses, count(*) AS streams,
           count(DISTINCT creator_ref COLLATE "C") AS creators, sum(timed)::bigint AS timed
    FROM stream_modules
    GROUP BY module
), metrics AS (
    SELECT module, metric, sum(value)::bigint AS value
    FROM growth_analytics_metrics
    WHERE creator_ref IS NOT NULL AND stream_ref IS NOT NULL
      AND occurred_at >= $1 AND occurred_at <= $2 {{creator}}
    GROUP BY 1, 2
), day_streams AS (
    SELECT (first_at AT TIME ZONE 'UTC')::date AS day, count(*) AS streams,
           count(*) FILTER (WHERE state = 'used') AS used, sum(uses)::bigint AS uses
    FROM streams
    GROUP BY 1
), day_seconds AS (
    -- Split each disjoint span at UTC midnight.
    SELECT d::date AS day,
           sum(extract(epoch FROM least(m.hi, (d + interval '1 day') AT TIME ZONE 'UTC')
                                - greatest(m.lo, d AT TIME ZONE 'UTC'))) AS seconds
    FROM merged m
    CROSS JOIN LATERAL generate_series(date_trunc('day', m.lo AT TIME ZONE 'UTC'), m.hi AT TIME ZONE 'UTC',
                                       interval '1 day') AS d
    WHERE m.grp = 'all' AND m.kind = 'closed'
    GROUP BY 1
), daily AS (
    SELECT day, coalesce(s.streams, 0) AS streams, coalesce(s.used, 0) AS used,
           coalesce(s.uses, 0) AS uses, coalesce(t.seconds, 0) AS seconds
    FROM day_streams s FULL JOIN day_seconds t USING (day)
    WHERE coalesce(s.streams, 0) > 0 OR coalesce(t.seconds, 0) > 0
)
-- engagement:aggregate-projection. The CTEs above are shared: creators.go
-- cuts here and appends the per-creator projection (creators_streams.sql).
SELECT
    (SELECT coalesce(jsonb_agg(jsonb_build_object(
                'grp', t.grp, 'creators', t.creators, 'channels', t.channels, 'streams', t.streams,
                'closed', t.closed, 'used', t.used, 'quiet_enabled', t.quiet_enabled, 'disabled', t.disabled,
                'unknown', t.unknown, 'enabled', t.enabled, 'uses', t.uses, 'timed_uses', t.timed_uses,
                'distinct_modules', coalesce(b.modules, 0), 'repeated_creators', coalesce(r.repeated, 0),
                'longest_streak', coalesce(k.longest, 0), 'pairs', coalesce(r.pairs, 0),
                'returned', coalesce(r.returned, 0), 'seconds', coalesce(i.seconds, 0),
                'covered_seconds', coalesce(i.covered, 0))), '[]'::jsonb)
     FROM totals t
     LEFT JOIN breadth b USING (grp)
     LEFT JOIN repeats r USING (grp)
     LEFT JOIN streaks k USING (grp)
     LEFT JOIN timing i USING (grp)),
    (SELECT creators FROM active),
    (SELECT module_creators FROM active),
    (SELECT jsonb_build_object('exploring', exploring, 'adopting', adopting, 'integrated', integrated, 'power', power)
     FROM depth),
    (SELECT coalesce(jsonb_agg(jsonb_build_object('module', module, 'uses', uses, 'streams', streams,
                                                  'creators', creators, 'timed', timed)), '[]'::jsonb)
     FROM module_totals),
    (SELECT coalesce(sum(characters), 0)::bigint FROM module_rows WHERE stream_ref IS NOT NULL),
    (SELECT coalesce(sum(credits), 0)::bigint FROM module_rows WHERE stream_ref IS NOT NULL),
    (SELECT coalesce(jsonb_agg(jsonb_build_object('action', action, 'reason', reason, 'initiator', initiator, 'count', n)
                               ORDER BY action COLLATE "C", reason COLLATE "C", initiator COLLATE "C"), '[]'::jsonb)
     FROM (SELECT action, reason, initiator, sum(uses)::bigint AS n
           FROM module_rows
           WHERE stream_ref IS NOT NULL AND action IS NOT NULL
           GROUP BY 1, 2, 3) moderation),
    (SELECT coalesce(jsonb_agg(jsonb_build_object('module', module, 'metric', metric, 'value', value)), '[]'::jsonb)
     FROM metrics),
    (SELECT coalesce(jsonb_agg(jsonb_build_object('date', to_char(day, 'YYYY-MM-DD'), 'streams', streams,
                                                  'used', used, 'uses', uses, 'seconds', seconds) ORDER BY day), '[]'::jsonb)
     FROM daily)
