-- $1 current start, $2 as of, $3 retained start. Only orders contribute
-- cash. Collapse to one row per payer before joining any other facts.
WITH orders AS (
    SELECT occurred_at,creator_ref,subscription_ref,amount_cents
    FROM growth_analytics_commercial
    WHERE type IN ('subscription_paid','pack_paid') AND occurred_at BETWEEN $3 AND $2
), payers AS (
    SELECT creator_ref, sum(amount_cents) AS gross, bool_and(amount_cents IS NOT NULL) AS priced,
           max(occurred_at) >= $1 AS current_payer,
           count(*) FILTER (WHERE subscription_ref IS NULL AND occurred_at >= $1) AS packs,
           max(occurred_at) FILTER (WHERE subscription_ref IS NULL AND occurred_at >= $1)
             - min(occurred_at) FILTER (WHERE subscription_ref IS NULL AND occurred_at >= $1) AS pack_span
    FROM orders GROUP BY creator_ref
), revenue AS (
    SELECT count(*) AS lifetime_payers, count(*) FILTER (WHERE current_payer) AS paying_creators,
           CASE WHEN bool_and(priced) THEN (sum(gross)/count(*)/100)::float8 END AS ltv,
           count(*) FILTER (WHERE packs>0) AS buyers,
           count(*) FILTER (WHERE packs>1) AS repeats,
           -- Sum of consecutive gaps equals last minus first per buyer.
           (sum(extract(epoch FROM pack_span))/nullif(sum(packs-1) FILTER (WHERE packs>1),0)/86400)::float8 AS gap
    FROM payers
), signed AS (
    SELECT creator_ref,min(occurred_at) AS signed_at
    FROM growth_analytics_events WHERE type='signup' AND occurred_at BETWEEN $3 AND $2
    GROUP BY creator_ref HAVING min(occurred_at) >= $1
), cohort AS (
    SELECT s.creator_ref, min(o.occurred_at)-s.signed_at AS delay
    FROM signed s LEFT JOIN orders o ON o.creator_ref=s.creator_ref AND o.subscription_ref IS NOT NULL
        AND o.occurred_at >= s.signed_at
    GROUP BY s.creator_ref,s.signed_at
), conversion AS (
    SELECT count(*) AS signups,count(delay) AS converted,
           (avg(extract(epoch FROM delay))/86400)::float8 AS days_to_pay
    FROM cohort
), consumers AS (
    SELECT DISTINCT creator_ref FROM growth_analytics_commercial
    WHERE type='usage' AND credits>0 AND occurred_at BETWEEN $1 AND $2
), packs AS (
    SELECT count(*) AS eligible,count(*) FILTER (WHERE p.packs>0) AS converted
    FROM consumers c LEFT JOIN payers p USING (creator_ref)
)
SELECT r.lifetime_payers,r.paying_creators,r.ltv,r.buyers,r.repeats,r.gap,
       c.signups,c.converted,c.days_to_pay,p.eligible,p.converted
FROM revenue r CROSS JOIN conversion c CROSS JOIN packs p
