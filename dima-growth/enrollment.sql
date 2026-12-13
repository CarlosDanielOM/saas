-- Keep the existing runtime event constraints intact for older writers.
CREATE TABLE IF NOT EXISTS growth_enrollment_events (
    event_id     text PRIMARY KEY CHECK (event_id ~ '^[0-9a-f]{32}$'),
    type         text NOT NULL CHECK (type IN ('registration_started','account_authorized','dashboard_return','feature_configured')),
    occurred_at  timestamptz NOT NULL,
    received_at  timestamptz NOT NULL DEFAULT now(),
    fingerprint  bytea NOT NULL CHECK (octet_length(fingerprint)=32),
    anon_ref     text CHECK (anon_ref ~ '^[0-9a-f]{64}$'),
    creator_ref  text CHECK (creator_ref ~ '^[0-9a-f]{64}$'),
    platform     text CHECK (platform IN ('twitch','kick')),
    channel_ref  text CHECK (channel_ref ~ '^[0-9a-f]{64}$'),
    account_role text CHECK (account_role IN ('broadcaster','bot')),
    module       text CHECK (module ~ '^[a-z_]{1,32}$'),
    CHECK ((anon_ref IS NOT NULL) = (type='registration_started')
       AND (creator_ref IS NOT NULL) = (type<>'registration_started')
       AND (platform IS NOT NULL) = (type IN ('account_authorized','feature_configured'))
       AND (channel_ref IS NOT NULL) = (platform IS NOT NULL)
       AND (account_role IS NOT NULL) = (type='account_authorized')
       AND (module IS NOT NULL) = (type='feature_configured'))
);

CREATE INDEX IF NOT EXISTS growth_enrollment_time ON growth_enrollment_events (occurred_at);
CREATE INDEX IF NOT EXISTS growth_enrollment_creator ON growth_enrollment_events (creator_ref,type,occurred_at)
    WHERE creator_ref IS NOT NULL;
CREATE INDEX IF NOT EXISTS growth_enrollment_starts ON growth_enrollment_events (anon_ref,occurred_at)
    WHERE type='registration_started';

CREATE OR REPLACE VIEW growth_analytics_enrollment AS
SELECT e.* FROM growth_enrollment_events e
WHERE NOT EXISTS (SELECT FROM growth_preferences p WHERE NOT p.product_analytics AND p.creator_ref=e.creator_ref)
  AND NOT EXISTS (SELECT FROM growth_identity_links l JOIN growth_preferences p USING(creator_ref)
                  WHERE NOT p.product_analytics AND l.anon_ref=e.anon_ref);
