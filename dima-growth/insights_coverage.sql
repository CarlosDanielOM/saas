-- $1 window start, $2 as of, $3 retained start, $4 previous window start,
-- $5 fixed module vocabulary. Count only the current and preceding windows.
-- Latest receipt dates and module timestamps are independent index probes.
-- Stream observations of every bot state are runtime feed receipts; they
-- never add module uses or module timestamps.
WITH recent AS (
    SELECT CASE WHEN type IN ('visit','signup','link') THEN 'acquisition' ELSE 'runtime' END AS source,
           CASE WHEN type='module_used' THEN module END AS module,
           count(*) FILTER (WHERE occurred_at >= $1) AS events,
           count(*) FILTER (WHERE occurred_at < $1) AS previous,
           coalesce(sum(activity_count) FILTER (WHERE occurred_at >= $1 AND type='module_used'), 0) AS uses
    FROM growth_analytics_events
    WHERE occurred_at BETWEEN $4 AND $2
    GROUP BY 1, 2
    UNION ALL
    SELECT 'enrollment', CASE WHEN type='feature_configured' THEN module END,
           count(*) FILTER (WHERE occurred_at >= $1), count(*) FILTER (WHERE occurred_at < $1), 0
    FROM growth_analytics_enrollment
    WHERE occurred_at BETWEEN $4 AND $2
    GROUP BY 1, 2
    UNION ALL
    SELECT 'runtime', NULL, count(*) FILTER (WHERE occurred_at >= $1), count(*) FILTER (WHERE occurred_at < $1), 0
    FROM growth_analytics_metrics
    WHERE occurred_at BETWEEN $4 AND $2
    UNION ALL
    SELECT 'runtime', NULL, count(*) FILTER (WHERE occurred_at >= $1), count(*) FILTER (WHERE occurred_at < $1), 0
    FROM growth_analytics_observations
    WHERE occurred_at BETWEEN $4 AND $2
    UNION ALL
    SELECT 'product', NULL, count(*) FILTER (WHERE occurred_at >= $1), count(*) FILTER (WHERE occurred_at < $1), 0
    FROM growth_product_events e
    WHERE occurred_at BETWEEN $4 AND $2
      AND NOT EXISTS (SELECT FROM growth_preferences p WHERE p.creator_ref=e.creator_ref AND NOT p.product_analytics)
    UNION ALL
    SELECT 'commercial', NULL, count(*) FILTER (WHERE occurred_at >= $1), count(*) FILTER (WHERE occurred_at < $1), 0
    FROM growth_analytics_commercial
    WHERE occurred_at BETWEEN $4 AND $2
), latest(source, received) AS (VALUES
    ('acquisition', (SELECT received_at FROM growth_analytics_events
        WHERE type IN ('visit','signup','link') AND occurred_at BETWEEN $3 AND $2 ORDER BY received_at DESC LIMIT 1)),
    ('runtime', (SELECT received_at FROM growth_analytics_events
        WHERE type IN ('module_used','stream_ended') AND occurred_at BETWEEN $3 AND $2 ORDER BY received_at DESC LIMIT 1)),
    ('runtime', (SELECT received_at FROM growth_analytics_metrics
        WHERE occurred_at BETWEEN $3 AND $2 ORDER BY received_at DESC LIMIT 1)),
    ('runtime', (SELECT received_at FROM growth_analytics_observations
        WHERE occurred_at BETWEEN $3 AND $2 ORDER BY received_at DESC LIMIT 1)),
    ('enrollment', (SELECT received_at FROM growth_analytics_enrollment
        WHERE occurred_at BETWEEN $3 AND $2 ORDER BY received_at DESC LIMIT 1)),
    ('product', (SELECT received_at FROM growth_product_events e
        WHERE occurred_at BETWEEN $3 AND $2
          AND NOT EXISTS (SELECT FROM growth_preferences p WHERE p.creator_ref=e.creator_ref AND NOT p.product_analytics)
        ORDER BY received_at DESC LIMIT 1)),
    ('commercial', (SELECT received_at FROM growth_analytics_commercial
        WHERE occurred_at BETWEEN $3 AND $2 ORDER BY received_at DESC LIMIT 1))
)
SELECT source,module,NULL::timestamptz,NULL::timestamptz,events,previous,uses FROM recent
UNION ALL
SELECT source,NULL,received,NULL,0,0,0 FROM latest
UNION ALL
SELECT 'runtime',m.name,NULL,(SELECT occurred_at FROM growth_analytics_events
    WHERE type='module_used' AND module=m.name AND occurred_at BETWEEN $3 AND $2 ORDER BY occurred_at DESC LIMIT 1),
    0,0,0 FROM unnest($5::text[]) m(name)
UNION ALL
SELECT 'enrollment',m.name,NULL,(SELECT occurred_at FROM growth_analytics_enrollment
    WHERE type='feature_configured' AND module=m.name AND occurred_at BETWEEN $3 AND $2 ORDER BY occurred_at DESC LIMIT 1),
    0,0,0 FROM unnest($5::text[]) m(name)
