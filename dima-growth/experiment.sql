-- Step 4.5 experiments. Additive only and safe to re-run on every start.
-- Assignment is computed from the pseudonymous creator ref and never stored;
-- only an explicit first exposure stores a row. Names are validated by the
-- engine, so a later experiment needs no constraint rewrite here.
CREATE TABLE IF NOT EXISTS growth_experiment_exposures (
    experiment     text        NOT NULL CHECK (experiment ~ '^[a-z][a-z0-9_]{0,63}$'),
    creator_ref    text        NOT NULL CHECK (creator_ref ~ '^[0-9a-f]{64}$'),
    creator_digest bytea       NOT NULL CHECK (creator_digest=sha256(convert_to('creator:'||creator_ref,'UTF8'))),
    variant        text        NOT NULL CHECK (variant IN ('control','treatment')),
    exposed_at     timestamptz NOT NULL CHECK (isfinite(exposed_at)),
    PRIMARY KEY (experiment, creator_ref)
);

CREATE INDEX IF NOT EXISTS growth_experiment_exposed ON growth_experiment_exposures (exposed_at);
CREATE INDEX IF NOT EXISTS growth_experiment_digest ON growth_experiment_exposures (creator_digest);

-- An older binary still inserts the tombstone during erasure. Keep its
-- rollback path safe even when it knows nothing about this table.
CREATE OR REPLACE FUNCTION growth_erase_experiments() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM growth_experiment_exposures WHERE creator_digest=NEW.digest;
    RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER growth_experiment_on_erase
    AFTER INSERT ON growth_erased FOR EACH ROW EXECUTE FUNCTION growth_erase_experiments();
