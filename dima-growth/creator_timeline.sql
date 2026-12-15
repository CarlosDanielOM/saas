-- Appended to the creator-scoped engagement CTEs. All sort keys are local to
-- this query. The only identifier visible to Admin is an opted-in replay UUID,
-- added separately by Go from the same read snapshot.
, live_modules AS (
    SELECT platform, channel_ref, stream_ref, jsonb_object_agg(module,uses) AS modules
    FROM stream_modules GROUP BY 1,2,3
), timeline AS (
    SELECT first_at AS at, 'stream' AS kind, s.platform || s.channel_ref || s.stream_ref AS tie,
           jsonb_build_object('platform',s.platform,'state',state,'ended_at',ended_at,
                              'count',uses,'modules',coalesce(m.modules,'{}'::jsonb)) AS detail
    FROM streams s LEFT JOIN live_modules m USING (platform,channel_ref,stream_ref)
    UNION ALL
    -- Lack of a stream link is not proof that the channel was offline.
    SELECT max(occurred_at), 'offline_use', platform || module,
           jsonb_build_object('platform',platform,'module',module,'count',sum(activity_count))
    FROM growth_analytics_events
    WHERE creator_ref=$3 AND occurred_at BETWEEN $1 AND $2 AND type='module_used' AND stream_ref IS NULL
    GROUP BY platform,module,(occurred_at AT TIME ZONE 'UTC')::date
    UNION ALL
    SELECT occurred_at,type,event_id,'{}'::jsonb FROM growth_analytics_events
    WHERE creator_ref=$3 AND occurred_at BETWEEN $1 AND $2 AND type='signup'
    UNION ALL
    SELECT occurred_at,type,event_id,jsonb_build_object('platform',platform,'module',module)
    FROM growth_analytics_enrollment
    WHERE creator_ref=$3 AND occurred_at BETWEEN $1 AND $2
      AND (type IN ('feature_configured','dashboard_return') OR (type='account_authorized' AND account_role='broadcaster'))
    UNION ALL
    SELECT occurred_at,'product_action',event_id,jsonb_build_object('action',product_action)
    FROM growth_product_events
    WHERE creator_ref=$3 AND occurred_at BETWEEN $1 AND $2
      AND NOT EXISTS (SELECT FROM growth_preferences WHERE creator_ref=$3 AND NOT product_analytics)
    UNION ALL
    SELECT occurred_at,type,event_id,jsonb_build_object('plan',plan,'status',status,'amount_cents',amount_cents)
    FROM growth_analytics_commercial
    WHERE creator_ref=$3 AND occurred_at BETWEEN $1 AND $2
      AND type IN ('subscription_paid','pack_paid','subscription_state')
)
SELECT jsonb_strip_nulls(detail || jsonb_build_object('at',at,'kind',kind))
FROM timeline ORDER BY at DESC,kind COLLATE "C",tie COLLATE "C" LIMIT $4
