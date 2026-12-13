-- dima-growth schema. Additive only: every statement is safe to re-run on
-- every start. Never drop or rewrite columns here; add new ones instead.

CREATE TABLE IF NOT EXISTS growth_events (
    event_id       text        PRIMARY KEY CHECK (event_id ~ '^[0-9a-f]{32}$'),
    type           text        NOT NULL CHECK (type IN ('visit', 'signup', 'link', 'module_used')),
    occurred_at    timestamptz NOT NULL,
    received_at    timestamptz NOT NULL DEFAULT now(),
    fingerprint    bytea       NOT NULL CHECK (octet_length(fingerprint) = 32),
    anon_ref       text        CHECK (anon_ref ~ '^[0-9a-f]{64}$'),
    creator_ref    text        CHECK (creator_ref ~ '^[0-9a-f]{64}$'),
    channel_ref    text        CHECK (channel_ref ~ '^[0-9a-f]{64}$'),
    stream_ref     text        CHECK (stream_ref ~ '^[0-9a-f]{64}$'),
    platform       text        CHECK (platform IN ('twitch', 'kick')),
    scope          text        CHECK (scope IN ('authorized', 'ecosystem')),
    module         text        CHECK (module ~ '^[a-z_]{1,32}$'),
    source         text        CHECK (source ~ '^[a-z_]{1,32}$'),
    campaign       text        CHECK (char_length(campaign) BETWEEN 1 AND 64),
    activity_count integer     CHECK (activity_count BETWEEN 1 AND 1000000)
);

-- Retention cleanup and windowed scans.
CREATE INDEX IF NOT EXISTS growth_events_occurred_idx ON growth_events (occurred_at);
CREATE INDEX IF NOT EXISTS growth_events_type_time_idx ON growth_events (type, occurred_at);
-- Attribution joins.
CREATE INDEX IF NOT EXISTS growth_events_visit_anon_idx
    ON growth_events (anon_ref, occurred_at) WHERE type = 'visit';
CREATE INDEX IF NOT EXISTS growth_events_signup_creator_idx
    ON growth_events (creator_ref, occurred_at) WHERE type = 'signup';
CREATE INDEX IF NOT EXISTS growth_events_module_creator_idx
    ON growth_events (creator_ref, occurred_at) WHERE type = 'module_used' AND creator_ref IS NOT NULL;

-- One anonymous ref belongs to at most one creator; a creator may have many.
CREATE TABLE IF NOT EXISTS growth_identity_links (
    anon_ref     text        PRIMARY KEY CHECK (anon_ref ~ '^[0-9a-f]{64}$'),
    creator_ref  text        NOT NULL CHECK (creator_ref ~ '^[0-9a-f]{64}$'),
    linked_at    timestamptz NOT NULL
);

CREATE INDEX IF NOT EXISTS growth_identity_links_creator_idx ON growth_identity_links (creator_ref);
CREATE INDEX IF NOT EXISTS growth_identity_links_linked_idx ON growth_identity_links (linked_at);
