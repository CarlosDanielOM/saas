-- Opt-in dashboard replay. Additive only and safe to re-run on every start.
-- A recording is a bounded schematic of safe dashboard controls and events:
-- enums and integers only, never text, URLs, attributes or field values.
-- Pages, kinds and roles are validated by the engine, so a later value needs
-- no constraint rewrite here.
CREATE TABLE IF NOT EXISTS growth_replay_preferences (
    creator_ref    text    PRIMARY KEY CHECK (creator_ref ~ '^[0-9a-f]{64}$'),
    creator_digest bytea   NOT NULL CHECK (creator_digest=sha256(convert_to('creator:'||creator_ref,'UTF8'))),
    version        bigint  NOT NULL CHECK (version > 0),
    enabled        boolean NOT NULL
);
CREATE INDEX IF NOT EXISTS growth_replay_preference_digest ON growth_replay_preferences (creator_digest);

-- Sessions exist only under an opt-in row; erasing it removes everything.
CREATE TABLE IF NOT EXISTS growth_replay_sessions (
    id          uuid        PRIMARY KEY,
    creator_ref text        NOT NULL REFERENCES growth_replay_preferences (creator_ref) ON DELETE CASCADE,
    version     bigint      NOT NULL CHECK (version > 0),
    started_at  timestamptz NOT NULL CHECK (isfinite(started_at)),
    frame_count smallint    NOT NULL CHECK (frame_count BETWEEN 1 AND 600),
    last_seq    smallint    NOT NULL CHECK (last_seq BETWEEN 0 AND 599),
    last_ms     integer     NOT NULL CHECK (last_ms BETWEEN 0 AND 1800000)
);
CREATE INDEX IF NOT EXISTS growth_replay_creator ON growth_replay_sessions (creator_ref, started_at) INCLUDE (frame_count);
CREATE INDEX IF NOT EXISTS growth_replay_started ON growth_replay_sessions (started_at) INCLUDE (frame_count);

-- Boxes pack 9 bytes each: role index, then x, y, w and h as big-endian
-- uint16 (see replayRoles in replay.go; append roles, never reorder).
CREATE TABLE IF NOT EXISTS growth_replay_frames (
    session_id uuid     NOT NULL REFERENCES growth_replay_sessions (id) ON DELETE CASCADE,
    seq        smallint NOT NULL CHECK (seq BETWEEN 0 AND 599),
    ms         integer  NOT NULL CHECK (ms BETWEEN 0 AND 1800000),
    page       text     NOT NULL CHECK (page ~ '^[a-z][a-z-]{0,31}$'),
    kind       text     NOT NULL CHECK (kind ~ '^[a-z]{1,16}$'),
    width      smallint NOT NULL CHECK (width BETWEEN 1 AND 10000),
    height     smallint NOT NULL CHECK (height BETWEEN 1 AND 10000),
    x          smallint NOT NULL CHECK (x BETWEEN 0 AND 1000),
    y          smallint NOT NULL CHECK (y BETWEEN 0 AND 1000),
    scroll     smallint NOT NULL CHECK (scroll BETWEEN 0 AND 100),
    boxes      bytea    NOT NULL CHECK (length(boxes) % 9 = 0 AND length(boxes) <= 288),
    PRIMARY KEY (session_id, seq)
);

-- An older binary still inserts the erasure tombstone and still turns product
-- analytics off. Keep both rollback paths deleting recordings even when that
-- binary knows nothing about these tables.
CREATE OR REPLACE FUNCTION growth_erase_replays() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM growth_replay_preferences WHERE creator_digest=NEW.digest;
    RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER growth_replay_on_erase
    AFTER INSERT ON growth_erased FOR EACH ROW EXECUTE FUNCTION growth_erase_replays();

-- Turning product analytics off revokes replay: recordings go and the opt-in
-- needs a fresh, explicit enable at a new version.
CREATE OR REPLACE FUNCTION growth_revoke_replays() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM growth_replay_sessions WHERE creator_ref=NEW.creator_ref;
    UPDATE growth_replay_preferences SET enabled=false, version=version+1
     WHERE creator_ref=NEW.creator_ref AND enabled;
    RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER growth_replay_on_analytics_off
    AFTER INSERT OR UPDATE ON growth_preferences FOR EACH ROW WHEN (NOT NEW.product_analytics)
    EXECUTE FUNCTION growth_revoke_replays();
