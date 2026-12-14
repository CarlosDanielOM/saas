-- Positive evidence from a currently live broadcaster. No viewer data or
-- stream metadata. A missing observation cannot prove a disabled bot.
CREATE TABLE IF NOT EXISTS growth_stream_observations (
    event_id text PRIMARY KEY CHECK (event_id ~ '^[0-9a-f]{32}$'),
    occurred_at timestamptz NOT NULL CHECK (isfinite(occurred_at)),
    received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    creator_ref text NOT NULL CHECK (creator_ref ~ '^[0-9a-f]{64}$'),
    creator_digest bytea NOT NULL CHECK (creator_digest=sha256(convert_to('creator:'||creator_ref,'UTF8'))),
    platform text NOT NULL CHECK (platform IN ('twitch','kick')),
    channel_ref text NOT NULL CHECK (channel_ref ~ '^[0-9a-f]{64}$'),
    stream_ref text NOT NULL CHECK (stream_ref ~ '^[0-9a-f]{64}$'),
    bot_state text NOT NULL CHECK (bot_state IN ('enabled','disabled','unknown')),
    plan_at_use text CHECK (plan_at_use IN ('free','premium','pro')),
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint)=32)
);
CREATE INDEX IF NOT EXISTS growth_observation_time ON growth_stream_observations(occurred_at);
CREATE INDEX IF NOT EXISTS growth_observation_received ON growth_stream_observations(received_at DESC);
CREATE INDEX IF NOT EXISTS growth_observation_creator ON growth_stream_observations(creator_ref,occurred_at);
CREATE INDEX IF NOT EXISTS growth_observation_digest ON growth_stream_observations(creator_digest);

-- A rollback binary still writes the erasure tombstone.
CREATE OR REPLACE FUNCTION growth_erase_observations() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM growth_stream_observations WHERE creator_digest=NEW.digest;
    RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER growth_observation_on_erase
    AFTER INSERT ON growth_erased FOR EACH ROW EXECUTE FUNCTION growth_erase_observations();

CREATE OR REPLACE VIEW growth_analytics_observations AS
SELECT o.* FROM growth_stream_observations o
WHERE NOT EXISTS (SELECT FROM growth_preferences p WHERE p.creator_ref=o.creator_ref AND NOT p.product_analytics);

-- An enabled stream can keep a creator active without manufacturing a
-- module, interaction, payment, activation milestone or dashboard visit.
CREATE OR REPLACE VIEW growth_creator_activity AS
SELECT creator_ref,platform,channel_ref,stream_ref,occurred_at,module,scope,plan_at_use,activity_count
FROM growth_analytics_events WHERE type='module_used'
UNION ALL
SELECT creator_ref,platform,channel_ref,stream_ref,occurred_at,NULL::text,'authorized'::text,plan_at_use,0
FROM growth_analytics_observations WHERE bot_state='enabled';
