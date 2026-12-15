-- Owner creator health, step 1: who is listed and in which order. $1 window
-- start and $2 end, both inclusive; $3 start of the previous equal window,
-- which ends just before $1; $4 row limit. Every source is an
-- analytics-visible view, so an opted-out creator never qualifies.
--
-- A creator qualifies with a current signup, broadcaster authorization,
-- configuration, subscription payment or subscription state, or with module
-- use of any scope (offline included) or stream evidence (any observation or
-- end) in the current or previous window. A bot authorization never
-- qualifies a creator, and nothing is inferred from missing data. Latest
-- qualifying evidence first, ties by ref.
WITH evidence AS (
    SELECT creator_ref, max(occurred_at) AS at
    FROM growth_analytics_events
    WHERE type IN ('module_used', 'stream_ended') AND creator_ref IS NOT NULL
      AND occurred_at >= $3 AND occurred_at <= $2
    GROUP BY creator_ref
    UNION ALL
    SELECT creator_ref, max(occurred_at)
    FROM growth_analytics_observations
    WHERE occurred_at >= $3 AND occurred_at <= $2
    GROUP BY creator_ref
    UNION ALL
    SELECT creator_ref, max(occurred_at)
    FROM growth_analytics_events
    WHERE type = 'signup' AND creator_ref IS NOT NULL
      AND occurred_at >= $1 AND occurred_at <= $2
    GROUP BY creator_ref
    UNION ALL
    SELECT creator_ref, max(occurred_at)
    FROM growth_analytics_enrollment
    WHERE (type = 'feature_configured' OR (type = 'account_authorized' AND account_role = 'broadcaster'))
      AND creator_ref IS NOT NULL AND occurred_at >= $1 AND occurred_at <= $2
    GROUP BY creator_ref
    UNION ALL
    SELECT creator_ref, max(occurred_at)
    FROM growth_analytics_commercial
    WHERE type IN ('subscription_paid', 'subscription_state')
      AND occurred_at >= $1 AND occurred_at <= $2
    GROUP BY creator_ref
)
SELECT creator_ref
FROM evidence
GROUP BY creator_ref
ORDER BY max(at) DESC, creator_ref COLLATE "C"
LIMIT $4
