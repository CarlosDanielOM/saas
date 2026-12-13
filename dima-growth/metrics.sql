-- A separate runtime table preserves the constraints and projections used
-- by older writers. Each row is a quantity, never a successful module use.
CREATE TABLE IF NOT EXISTS growth_module_metrics (
    event_id text PRIMARY KEY CHECK (event_id ~ '^[0-9a-f]{32}$'),
    occurred_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint)=32),
    creator_ref text CHECK (creator_ref ~ '^[0-9a-f]{64}$'),
    platform text NOT NULL CHECK (platform IN ('twitch','kick')),
    channel_ref text NOT NULL CHECK (channel_ref ~ '^[0-9a-f]{64}$'),
    stream_ref text CHECK (stream_ref ~ '^[0-9a-f]{64}$'),
    scope text NOT NULL CHECK (scope IN ('authorized','ecosystem')),
    module text NOT NULL,
    metric text NOT NULL,
    value integer NOT NULL CHECK (value BETWEEN 1 AND 1000000000),
    CHECK ((module='commands' AND metric IN ('created','enabled'))
        OR (module='timers' AND metric='active')
        OR (module='overlays' AND metric IN ('connected','component','active_seconds'))
        OR (module='triggers' AND metric IN ('activated','actions'))
        OR (module='tts' AND metric IN ('credits','characters'))
        OR (module='ai' AND metric IN ('requests','credits','tokens'))
        OR (module='pets' AND metric IN ('sessions','interactions','active_seconds'))
        OR (module='alerts' AND metric='delivered'))
);

CREATE INDEX IF NOT EXISTS growth_metric_time ON growth_module_metrics (occurred_at);
CREATE INDEX IF NOT EXISTS growth_metric_creator_time ON growth_module_metrics (creator_ref,occurred_at)
    WHERE creator_ref IS NOT NULL;

CREATE OR REPLACE VIEW growth_analytics_metrics AS
SELECT m.* FROM growth_module_metrics m
WHERE NOT EXISTS (SELECT FROM growth_preferences p WHERE NOT p.product_analytics AND p.creator_ref=m.creator_ref);
