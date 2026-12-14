-- $1 report end, $2 the 12 ascending 7-day bin starts (oldest first, the
-- last is $1 minus 7 days), $3 current 30-day start, $4 previous 30-day
-- start, $5 retained start. Every linked creator counts,
-- regardless of signup: a successful module use or an observed live stream
-- with the bot enabled (growth_creator_activity projects observations into
-- the authorized scope). Current windows include their start; each preceding
-- window ends just before the next one starts.
WITH binned AS (
    -- width_bucket counts the bin starts at or before the use, so bin 0 is
    -- the current 7 days and bin 11 the oldest. One row per creator and bin.
    SELECT creator_ref, 12 - width_bucket(occurred_at, $2::timestamptz[]) AS bin,
           bool_or(occurred_at >= $3) AS current30,
           bool_or(occurred_at >= $4 AND occurred_at < $3) AS previous30
    FROM growth_creator_activity
    WHERE creator_ref IS NOT NULL
      AND occurred_at >= ($2::timestamptz[])[1] AND occurred_at <= $1
    GROUP BY 1, 2
), creators AS (
    -- Bins are distinct and sorted, so the leading run from bin 0 is where
    -- each bin equals its position. Twelve bins cap the streak.
    SELECT creator_ref, bool_or(bin=0) AS current7, bool_or(bin=1) AS previous7,
           bool_or(current30) AS current30, bool_or(previous30) AS previous30,
           count(*) FILTER (WHERE bin = nth - 1) AS streak
    FROM (SELECT *, row_number() OVER (PARTITION BY creator_ref COLLATE "C" ORDER BY bin) AS nth FROM binned) b
    GROUP BY creator_ref
)
SELECT count(*) FILTER (WHERE previous7),
       count(*) FILTER (WHERE previous7 AND current7),
       count(*) FILTER (WHERE previous30),
       count(*) FILTER (WHERE previous30 AND current30),
       count(*) FILTER (WHERE previous30 AND NOT current30),
       count(*) FILTER (WHERE current30 AND NOT previous30 AND (EXISTS (
           SELECT FROM growth_events e
           WHERE e.type='module_used' AND e.creator_ref=c.creator_ref
             AND e.occurred_at >= $5 AND e.occurred_at < $4
       ) OR EXISTS (
           SELECT FROM growth_stream_observations o
           WHERE o.bot_state='enabled' AND o.creator_ref=c.creator_ref
             AND o.occurred_at >= $5 AND o.occurred_at < $4
       ))),
       coalesce((SELECT jsonb_agg(jsonb_build_object('weeks', streak, 'creators', n) ORDER BY streak)
                 FROM (SELECT streak, count(*) AS n FROM creators WHERE streak > 0 GROUP BY streak) s), '[]'::jsonb)
FROM creators c
