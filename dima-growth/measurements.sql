-- Upgrade the deployed v1 schema as well as fresh databases. The old service
-- may continue inserting rows without measurement fields during rollback.
ALTER TABLE growth_events
    ADD COLUMN IF NOT EXISTS tts_characters integer CHECK (tts_characters BETWEEN 1 AND 1000000),
    ADD COLUMN IF NOT EXISTS voice_tier text CHECK (voice_tier IN ('standard','ai')),
    ADD COLUMN IF NOT EXISTS overlay_seconds integer CHECK (overlay_seconds BETWEEN 1 AND 86400),
    ADD COLUMN IF NOT EXISTS stream_seconds integer CHECK (stream_seconds BETWEEN 1 AND 604800),
    ADD COLUMN IF NOT EXISTS command_kind text CHECK (command_kind IN ('custom','built_in')),
    ADD COLUMN IF NOT EXISTS moderation_action text CHECK (moderation_action IN ('ban','timeout','message_deleted','attack_mitigated')),
    ADD COLUMN IF NOT EXISTS moderation_reason text CHECK (moderation_reason IN ('follow_bot','spam','ads','self_promotion','profanity','insults','scam','raid','rule','other')),
    ADD COLUMN IF NOT EXISTS initiator text CHECK (initiator IN ('automatic','manual'));
DO $$
BEGIN
    -- Replace the original inline check once, in the startup schema transaction.
    IF NOT EXISTS (SELECT FROM pg_constraint WHERE conrelid='growth_events'::regclass AND conname='growth_voice_tier_v3') THEN
        ALTER TABLE growth_events DROP CONSTRAINT IF EXISTS growth_events_voice_tier_check,
            ADD CONSTRAINT growth_voice_tier_v3 CHECK (voice_tier IN ('standard','quality','ai'));
    END IF;
    IF NOT EXISTS (SELECT FROM pg_constraint WHERE conrelid='growth_events'::regclass AND conname='growth_event_details_v2') THEN
        ALTER TABLE growth_events DROP CONSTRAINT growth_events_type_check,
        ADD CONSTRAINT growth_event_details_v2 CHECK (
            type IN ('visit','signup','link','module_used','stream_ended')
            AND ((type='stream_ended') = (stream_seconds IS NOT NULL))
            AND (type<>'stream_ended' OR (platform IS NOT NULL AND channel_ref IS NOT NULL AND stream_ref IS NOT NULL
                AND scope IS NOT NULL AND module IS NULL AND activity_count IS NULL))
            AND ((tts_characters IS NULL AND voice_tier IS NULL) OR (type='module_used' AND module IS NOT DISTINCT FROM 'tts'))
            AND (overlay_seconds IS NULL OR (type='module_used' AND module IS NOT DISTINCT FROM 'overlays'))
            AND (command_kind IS NULL OR (type='module_used' AND module IS NOT DISTINCT FROM 'commands'))
            AND (num_nonnulls(moderation_action,moderation_reason,initiator)=0 OR
                (num_nonnulls(moderation_action,moderation_reason,initiator)=3 AND type='module_used'
                    AND module IS NOT DISTINCT FROM 'moderation' AND activity_count IS NOT DISTINCT FROM 1))
        );
    END IF;
END $$;
CREATE UNIQUE INDEX IF NOT EXISTS growth_stream_end_once ON growth_events(platform,channel_ref,stream_ref)
    WHERE type='stream_ended';
CREATE INDEX IF NOT EXISTS growth_creator_time ON growth_events(creator_ref,occurred_at) WHERE creator_ref IS NOT NULL;
CREATE INDEX IF NOT EXISTS growth_detail_time ON growth_events(occurred_at)
    WHERE command_kind IS NOT NULL OR voice_tier IS NOT NULL OR moderation_action IS NOT NULL OR
        tts_characters IS NOT NULL OR overlay_seconds IS NOT NULL OR stream_seconds IS NOT NULL;

-- No raw IDs. Hashes of domain-separated pseudonyms reject late replays.
CREATE TABLE IF NOT EXISTS growth_erased (
    digest bytea PRIMARY KEY CHECK (octet_length(digest)=32),
    erased_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS growth_erased_at ON growth_erased(erased_at);
