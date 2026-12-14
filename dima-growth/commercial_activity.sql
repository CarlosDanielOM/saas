-- $1 current start, $2 as of, $3 retained start, $4 previous start.
-- State snapshots and paid orders can arrive in either order. Keep the
-- original observations for trials and first payments. Resolve simultaneous
-- state changes once, before deriving transitions or either boundary.
WITH observations AS (
    SELECT subscription_ref,creator_ref,event_id,occurred_at,plan,cadence,status,period_end,amount_cents
    FROM growth_analytics_commercial
    WHERE subscription_ref IS NOT NULL AND occurred_at BETWEEN $3 AND $2
), milestones AS (
    SELECT subscription_ref,min(occurred_at) FILTER (WHERE status='trialing') AS trial_at,
           min(occurred_at) FILTER (WHERE status IS NULL) AS first_paid,
           max(occurred_at) FILTER (WHERE status IS NULL) AS last_paid
    FROM observations GROUP BY subscription_ref
), trials AS (
    SELECT count(*) FILTER (WHERE first_paid >= $1) AS first_payments,
           count(*) FILTER (WHERE trial_at >= $1) AS trial_starts,
           count(*) FILTER (WHERE trial_at >= $1 AND last_paid >= trial_at) AS trial_conversions
    FROM milestones
), states AS (
    SELECT DISTINCT ON (subscription_ref,occurred_at)
           subscription_ref,creator_ref,occurred_at,plan,cadence,coalesce(status,'active') AS state,period_end
    FROM observations
    ORDER BY subscription_ref,occurred_at,
        CASE status WHEN 'ended' THEN 5 WHEN 'canceling' THEN 4 WHEN 'past_due' THEN 3
                    WHEN 'active' THEN 2 WHEN 'trialing' THEN 0 ELSE 1 END DESC,event_id DESC
), changes AS (
    SELECT *,lag(state) OVER seq AS prior_state,lag(plan) OVER seq AS prior_plan,
           lead(occurred_at) OVER seq AS next_at
    FROM states WINDOW seq AS (PARTITION BY subscription_ref ORDER BY occurred_at)
), transitions AS (
    SELECT count(*) FILTER (WHERE prior_plan='premium' AND plan='pro' AND state IN ('active','canceling')
                                 AND prior_state IN ('active','canceling')) AS upgrades,
           count(*) FILTER (WHERE prior_plan='pro' AND plan='premium' AND state IN ('active','canceling')
                                 AND prior_state IN ('active','canceling')) AS downgrades,
           count(*) FILTER (WHERE state IN ('canceling','ended')
                                 AND coalesce(prior_state,'') NOT IN ('canceling','ended')) AS cancellations
    FROM changes WHERE occurred_at >= $1
), boundaries AS (
    -- The starting population is measured immediately before the first
    -- included event. An end exactly at $1 therefore counts as churn.
    SELECT c.*,coalesce(c.period_end,(
        SELECT e.period_end FROM growth_analytics_commercial e
        WHERE e.subscription_ref=c.subscription_ref AND e.occurred_at BETWEEN $3 AND c.occurred_at
          AND e.period_end IS NOT NULL AND (e.period_end>c.occurred_at OR c.state='canceling')
        ORDER BY e.occurred_at DESC,e.event_id DESC LIMIT 1
    )) AS ends
    FROM changes c WHERE state IN ('active','canceling') AND (next_at IS NULL OR (occurred_at<$1 AND next_at >= $1))
), active AS (
    SELECT *,occurred_at < $1 AND (ends IS NULL OR ends >= $1) AS starting,
           next_at IS NULL AND (ends IS NULL OR ends > $2) AS current_paid
    FROM boundaries
), customers AS (
    -- One creator can have overlapping subscriptions. Count them once for
    -- churn and plan membership, but each active contract once for MRR.
    SELECT creator_ref,bool_or(starting) AS starting,bool_or(current_paid) AS current_paid,
           bool_or(current_paid AND plan='pro') AS pro
    FROM active GROUP BY creator_ref
), population AS (
    SELECT count(*) FILTER (WHERE starting) AS starting_paid,
           count(*) FILTER (WHERE starting AND NOT current_paid) AS churned,
           count(*) FILTER (WHERE current_paid AND NOT pro) AS premium,
           count(*) FILTER (WHERE current_paid AND pro) AS pro
    FROM customers
), prices AS (
    -- Prefer an observed recurring price over the gross amount of a
    -- possibly discounted invoice. Do not copy a price across tiers.
    SELECT DISTINCT ON (subscription_ref,plan,cadence) subscription_ref,plan,cadence,amount_cents
    FROM observations WHERE amount_cents IS NOT NULL
    ORDER BY subscription_ref,plan,cadence,(status IS NOT NULL) DESC,occurred_at DESC,event_id DESC
), recurring AS (
    SELECT CASE WHEN count(*)<>count(p.amount_cents) THEN NULL
                WHEN count(*)>0 THEN (sum(p.amount_cents::numeric * CASE a.cadence WHEN 'monthly' THEN 12 ELSE 1 END)/1200)::float8
                WHEN EXISTS (SELECT FROM observations) THEN 0::float8 END AS mrr
    FROM active a LEFT JOIN prices p USING (subscription_ref,plan,cadence)
    WHERE a.current_paid
), activity AS (
    -- Count attributed runtime uses once. Commercial usage rows are solely
    -- credit and cost observations, which can overlap these executions. An
    -- observed live stream with the bot enabled is activity with module NULL
    -- and no uses: it makes a creator active, never adds breadth or a feature.
    SELECT creator_ref,module,min(occurred_at)<$1 AS previous,max(occurred_at)>=$1 AS recent,
           sum(activity_count) FILTER (WHERE occurred_at >= $1) AS uses
    FROM growth_creator_activity
    WHERE creator_ref IS NOT NULL AND occurred_at BETWEEN $4 AND $2
    GROUP BY creator_ref,module
), creators AS (
    SELECT creator_ref,bool_or(previous) AS previous,bool_or(recent) AS active_now,
           count(*) FILTER (WHERE recent AND module IS NOT NULL) AS breadth
    FROM activity GROUP BY creator_ref
), members AS (
    SELECT a.*,coalesce(c.current_paid,false) AS paying,
           NOT a.previous AND (EXISTS (
               SELECT FROM growth_analytics_events e
               WHERE e.creator_ref=a.creator_ref AND e.type='module_used'
                 AND e.occurred_at >= $3 AND e.occurred_at < $4
           ) OR EXISTS (
               SELECT FROM growth_analytics_observations o
               WHERE o.creator_ref=a.creator_ref AND o.bot_state='enabled'
                 AND o.occurred_at >= $3 AND o.occurred_at < $4
           )) AS came_back
    FROM creators a LEFT JOIN customers c USING (creator_ref)
), segments AS (
    -- The plan comes from the latest commercial observation or the latest
    -- plan recorded at runtime (a module use or an enabled observation).
    SELECT count(*) FILTER (WHERE breadth=1 AND NOT previous AND NOT came_back) AS exploring,
           count(*) FILTER (WHERE active_now AND NOT paying AND latest.plan='free') AS active_free,
           count(*) FILTER (WHERE breadth>=3 AND NOT paying AND latest.plan='free') AS engaged_free,
           count(*) FILTER (WHERE NOT active_now) AS at_risk,
           count(*) FILTER (WHERE came_back) AS returning_count
    FROM members m LEFT JOIN LATERAL (
        SELECT observed.plan FROM (
            (SELECT plan,occurred_at,1 AS priority,event_id FROM growth_analytics_commercial
             WHERE creator_ref=m.creator_ref AND occurred_at BETWEEN $3 AND $2 AND plan<>'unknown'
             ORDER BY occurred_at DESC,event_id DESC LIMIT 1)
            UNION ALL
            (SELECT plan_at_use,occurred_at,2,event_id FROM growth_analytics_events
             WHERE type='module_used' AND creator_ref=m.creator_ref AND occurred_at BETWEEN $1 AND $2 AND plan_at_use IS NOT NULL
             ORDER BY occurred_at DESC,event_id DESC LIMIT 1)
            UNION ALL
            (SELECT plan_at_use,occurred_at,2,event_id FROM growth_analytics_observations
             WHERE bot_state='enabled' AND creator_ref=m.creator_ref AND occurred_at BETWEEN $1 AND $2 AND plan_at_use IS NOT NULL
             ORDER BY occurred_at DESC,event_id DESC LIMIT 1)
        ) observed ORDER BY occurred_at DESC,priority DESC,event_id DESC LIMIT 1
    ) latest ON true
), features AS (
    -- Feature retention keeps its module-use definition: previous users of
    -- the feature who used any module in the current window.
    SELECT a.module AS feature,count(*) FILTER (WHERE a.recent) AS creators,coalesce(sum(a.uses),0)::bigint AS uses,
           count(*) FILTER (WHERE a.previous) AS previous_creators,
           count(*) FILTER (WHERE a.previous AND m.breadth>0) AS retained_creators,
           count(*) FILTER (WHERE a.recent AND m.paying) AS paid_creators
    FROM activity a JOIN members m USING (creator_ref) WHERE a.module IS NOT NULL GROUP BY a.module
)
SELECT t.first_payments,t.trial_starts,t.trial_conversions,x.upgrades,x.downgrades,x.cancellations,
       p.starting_paid,p.churned,p.premium,p.pro,r.mrr,
       s.exploring,s.active_free,s.engaged_free,s.at_risk,s.returning_count,
       coalesce((SELECT jsonb_agg(f ORDER BY feature) FROM features f),'[]'::jsonb)
FROM trials t CROSS JOIN transitions x CROSS JOIN population p CROSS JOIN recurring r CROSS JOIN segments s
