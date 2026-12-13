-- Additive upgrade. A v2 writer leaves absent provenance restricted.
ALTER TABLE growth_events
    ADD COLUMN IF NOT EXISTS input_origin text CHECK (input_origin IS NULL OR (module IS NOT DISTINCT FROM 'tts' AND (input_origin IN ('creator_template','dashboard','unknown') OR input_origin IS NOT DISTINCT FROM platform))),
    ADD COLUMN IF NOT EXISTS measured_by text CHECK (measured_by IN ('provider','cdom') AND tts_characters IS NOT NULL OR measured_by IS NULL),
    ADD COLUMN IF NOT EXISTS credits_spent integer CHECK (credits_spent IS NULL OR (module IS NOT DISTINCT FROM 'tts' AND credits_spent BETWEEN 1 AND 9999999));

CREATE TABLE IF NOT EXISTS growth_preferences (
    creator_ref text PRIMARY KEY,
    version bigint NOT NULL CHECK (version > 0),
    product_analytics boolean NOT NULL,
    wrapped boolean NOT NULL,
    personalization_since timestamptz,
    same_product_since timestamptz,
    cross_product_since timestamptz,
    CHECK (product_analytics OR (NOT wrapped AND personalization_since IS NULL
           AND same_product_since IS NULL AND cross_product_since IS NULL))
);

-- No platform or event payload. The credential determines the product and origin.
CREATE TABLE IF NOT EXISTS growth_product_events (
    event_id text PRIMARY KEY,
    creator_ref text NOT NULL,
    product text NOT NULL CHECK (product='domdimabot'),
    origin text NOT NULL,
    product_action text NOT NULL,
    occurred_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    fingerprint bytea NOT NULL,
    CHECK ((origin='cdom_product' AND product_action IN ('command_saved','overlay_saved','voice_selected','editor_limit_reached'))
        OR (origin='cdom_business' AND product_action='credit_pack_purchased'))
);
CREATE INDEX IF NOT EXISTS growth_product_creator ON growth_product_events (creator_ref,occurred_at);
CREATE INDEX IF NOT EXISTS growth_product_expiry ON growth_product_events (occurred_at);

CREATE INDEX IF NOT EXISTS growth_opted_out ON growth_preferences (creator_ref) WHERE NOT product_analytics;
CREATE INDEX IF NOT EXISTS growth_detail_time_v3 ON growth_events (occurred_at)
    WHERE command_kind IS NOT NULL OR voice_tier IS NOT NULL OR moderation_action IS NOT NULL OR
          tts_characters IS NOT NULL OR overlay_seconds IS NOT NULL OR stream_seconds IS NOT NULL OR credits_spent IS NOT NULL;

-- Optional for pre-commercial writers. Never infer a free plan from missing payment history.
ALTER TABLE growth_events ADD COLUMN IF NOT EXISTS plan_at_use text
    CHECK (plan_at_use IS NULL OR (type='module_used' AND creator_ref IS NOT NULL AND plan_at_use IN ('free','premium','pro')));

CREATE OR REPLACE VIEW growth_analytics_events AS
SELECT e.* FROM growth_events e
WHERE NOT EXISTS (SELECT FROM growth_preferences p WHERE NOT p.product_analytics AND p.creator_ref=e.creator_ref)
  AND NOT EXISTS (SELECT FROM growth_identity_links l JOIN growth_preferences p USING(creator_ref)
                  WHERE NOT p.product_analytics AND l.anon_ref=e.anon_ref);

-- Only this projection can feed decisions. Never join usage, recap, identity
-- or channel data here, even to suppress a suggestion.
CREATE OR REPLACE VIEW growth_signals AS
SELECT e.event_id,e.creator_ref,e.product,e.product_action,e.occurred_at,g.purpose
FROM growth_product_events e JOIN growth_preferences p USING(creator_ref)
CROSS JOIN LATERAL (VALUES
   ('personalization',p.personalization_since),
   ('same_product_offers',p.same_product_since),
   ('cross_product_offers',p.cross_product_since)
) AS g(purpose,since)
WHERE p.product_analytics AND g.since IS NOT NULL
  AND e.occurred_at >= g.since AND e.received_at >= g.since
  AND e.occurred_at <= statement_timestamp() AND e.received_at <= statement_timestamp()
  AND ((e.origin='cdom_product' AND e.product_action IN ('command_saved','overlay_saved','voice_selected','editor_limit_reached'))
    OR (e.origin='cdom_business' AND e.product_action='credit_pack_purchased' AND g.purpose='same_product_offers'));
