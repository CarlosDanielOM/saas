-- Only creator-attributed activity. No visit, campaign or viewer data survives here.
CREATE TABLE IF NOT EXISTS growth_wrap_daily (
    creator_ref text NOT NULL,
    day date NOT NULL,
    platform text NOT NULL,
    channel_ref text NOT NULL,
    module text NOT NULL,
    uses bigint NOT NULL CHECK (uses > 0),
    PRIMARY KEY (creator_ref, day, platform, channel_ref, module)
);
CREATE INDEX IF NOT EXISTS growth_wrap_expiry ON growth_wrap_daily(day);

-- A stream can span midnight and invoke many modules. Count once per UTC year
-- with activity. No stream timestamps or content are needed for this set.
CREATE TABLE IF NOT EXISTS growth_wrap_streams (
    creator_ref text NOT NULL,
    year integer NOT NULL,
    platform text NOT NULL,
    channel_ref text NOT NULL,
    stream_ref text NOT NULL,
    last_day date NOT NULL,
    PRIMARY KEY (creator_ref, year, platform, channel_ref, stream_ref)
);
CREATE INDEX IF NOT EXISTS growth_stream_expiry ON growth_wrap_streams(last_day);
