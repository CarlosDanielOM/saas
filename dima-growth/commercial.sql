-- A separate ID space and closed, typed columns. Nothing in this table
-- participates in growth_signals, wrap, or the runtime usage counts.
CREATE TABLE IF NOT EXISTS growth_commercial_events (
    event_id text PRIMARY KEY CHECK (event_id ~ '^[0-9a-f]{32}$'),
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint)=32),
    occurred_at timestamptz NOT NULL CHECK (isfinite(occurred_at)),
    received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    creator_ref text NOT NULL CHECK (creator_ref ~ '^[0-9a-f]{64}$'),
    creator_digest bytea NOT NULL CHECK (creator_digest=sha256(convert_to('creator:'||creator_ref,'UTF8'))),
    type text NOT NULL CHECK (type IN ('subscription_paid','subscription_state','pack_paid','usage','grant','debit')),
    plan text NOT NULL CHECK (plan IN ('free','premium','pro','unknown')),
    subscription_ref text CHECK (subscription_ref ~ '^[0-9a-f]{64}$'),
    cadence text CHECK (cadence IN ('monthly','yearly')),
    status text CHECK (status IN ('trialing','active','past_due','canceling','ended')),
    period_end timestamptz CHECK (isfinite(period_end)),
    amount_cents integer CHECK (amount_cents BETWEEN 1 AND 1000000000),
    feature text CHECK (feature IN ('tts','ai','moderation','clips','other')),
    credits bigint CHECK (credits BETWEEN 0 AND 1000000000000 AND (type='usage' OR credits>0)),
    cost_nanos bigint CHECK (cost_nanos BETWEEN 0 AND 100000000000000),
    kind text CHECK (kind IN ('pack','plan','other')),
    CHECK ((subscription_ref IS NOT NULL) = (type IN ('subscription_paid','subscription_state'))
       AND (subscription_ref IS NULL OR plan IN ('premium','pro'))
       AND (cadence IS NOT NULL) = (subscription_ref IS NOT NULL)
       AND (status IS NOT NULL) = (type='subscription_state')
       AND (period_end IS NULL OR subscription_ref IS NOT NULL)
       AND (amount_cents IS NULL OR subscription_ref IS NOT NULL OR type='pack_paid')
       AND (feature IS NOT NULL) = (type='usage')
       AND (cost_nanos IS NULL OR type='usage')
       AND (kind IS NOT NULL) = (type='grant')
       AND (type='pack_paid' OR (credits IS NOT NULL) = (type IN ('usage','grant','debit'))))
);

CREATE INDEX IF NOT EXISTS growth_commercial_time ON growth_commercial_events (occurred_at);
CREATE INDEX IF NOT EXISTS growth_commercial_creator ON growth_commercial_events (creator_ref,occurred_at DESC,event_id DESC);
CREATE INDEX IF NOT EXISTS growth_commercial_digest ON growth_commercial_events (creator_digest);
CREATE INDEX IF NOT EXISTS growth_commercial_subscription ON growth_commercial_events (subscription_ref,occurred_at,event_id)
    WHERE subscription_ref IS NOT NULL;
CREATE INDEX IF NOT EXISTS growth_commercial_orders ON growth_commercial_events (creator_ref,occurred_at)
    WHERE type IN ('subscription_paid','pack_paid');

-- An older binary still inserts the tombstone during erasure. Keep its
-- rollback path safe even when it knows nothing about this table.
CREATE OR REPLACE FUNCTION growth_erase_commercial() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM growth_commercial_events WHERE creator_digest=NEW.digest;
    RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER growth_commercial_on_erase
    AFTER INSERT ON growth_erased FOR EACH ROW EXECUTE FUNCTION growth_erase_commercial();

CREATE OR REPLACE VIEW growth_analytics_commercial AS
SELECT e.* FROM growth_commercial_events e
WHERE NOT EXISTS (SELECT FROM growth_preferences p WHERE NOT p.product_analytics AND p.creator_ref=e.creator_ref);
