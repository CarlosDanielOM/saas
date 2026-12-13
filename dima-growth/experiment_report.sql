-- $1 experiment, $2 as of, $3 retained start. Exposures of opted-out
-- creators are hidden. Outcomes come only from retained analytics views,
-- strictly after exposure, and count only windows closed by $2. Fixed hour
-- intervals keep every window independent of time zones and DST.
WITH exposed AS (
    SELECT x.creator_ref, x.variant, x.exposed_at
    FROM growth_experiment_exposures x
    WHERE x.experiment=$1 AND x.exposed_at >= $3 AND x.exposed_at <= $2
      AND NOT EXISTS (SELECT FROM growth_preferences p WHERE NOT p.product_analytics AND p.creator_ref=x.creator_ref)
), outcomes AS (
    SELECT e.variant,
           e.exposed_at + interval '24 hours' <= $2 AS activation_closed,
           EXISTS (SELECT FROM growth_analytics_events u
                   WHERE u.type='module_used' AND u.scope='authorized' AND u.creator_ref=e.creator_ref
                     AND u.occurred_at >= e.exposed_at AND u.occurred_at < e.exposed_at + interval '24 hours') AS activated,
           e.exposed_at + interval '192 hours' <= $2 AS retention_closed,
           EXISTS (SELECT FROM growth_analytics_events u
                   WHERE u.type='module_used' AND u.scope='authorized' AND u.creator_ref=e.creator_ref
                     AND u.occurred_at >= e.exposed_at + interval '168 hours'
                     AND u.occurred_at < e.exposed_at + interval '192 hours') AS retained,
           e.exposed_at + interval '720 hours' <= $2
             AND NOT EXISTS (SELECT FROM growth_analytics_commercial c
                             WHERE c.type='subscription_paid' AND c.creator_ref=e.creator_ref
                               AND c.occurred_at < e.exposed_at) AS conversion_eligible,
           EXISTS (SELECT FROM growth_analytics_commercial c
                   WHERE c.type='subscription_paid' AND c.creator_ref=e.creator_ref
                     AND c.occurred_at >= e.exposed_at AND c.occurred_at < e.exposed_at + interval '720 hours') AS converted
    FROM exposed e
)
SELECT variant, count(*),
       count(*) FILTER (WHERE activation_closed),
       count(*) FILTER (WHERE activation_closed AND activated),
       count(*) FILTER (WHERE retention_closed),
       count(*) FILTER (WHERE retention_closed AND retained),
       count(*) FILTER (WHERE conversion_eligible),
       count(*) FILTER (WHERE conversion_eligible AND converted)
FROM outcomes GROUP BY variant
