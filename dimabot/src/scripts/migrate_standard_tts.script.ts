/**
 * One-time release migration for the Standard voice (2026-11-24): self-hosted Kokoro replaced Piper.
 *
 * The code already reads every older document correctly (`standardVoiceChoice`, `normalizePetTts`); this
 * stores that reading so it no longer depends on the old fields. It is additive for channel settings, so
 * the code released before it can still be rolled back without touching data:
 * - channel_tts_settings without `voices.gender`: set `voices.gender` and `voices.override` (Piper,
 *   Fish and everyone else → male; a Kokoro channel keeps its voice: em_alex → male, em_santa → male with
 *   em_santa as the other voice). provider, voices.en/es and the retired kokoroDefault stay as they are.
 * - pet_settings with a Piper voice: provider kokoro and the Standard voice that replaced it (Ald →
 *   em_alex). The older code also speaks kokoro pets. revision is not bumped (the pet reads the same).
 *
 * `--downgrade` prepares the opposite for a code rollback: Piper voices back in voices.en/es and the
 * chosen Standard voice in kokoroDefault, so the code released before 2026-11-24 reads every channel.
 *
 * Every plan holds each touched document in full (the backup) plus the exact before/after values of the
 * fields it changes; apply and rollback are compare-and-set on those fields, so a newer edit wins.
 *
 *   node dist/scripts/migrate_standard_tts.script.js --plan                      (dry run, no writes)
 *   node dist/scripts/migrate_standard_tts.script.js --prepare /tmp/plan.json    (or --downgrade /tmp/plan.json)
 *   node dist/scripts/migrate_standard_tts.script.js --apply /tmp/plan.json
 *   node dist/scripts/migrate_standard_tts.script.js --rollback /tmp/plan.json
 */
import fs from 'node:fs/promises';
import { createHash } from 'node:crypto';
import mongoose, { Types } from 'mongoose';
import { ChannelTtsSettingsSchema, standardVoiceChoice, type ChannelTtsSettingsData } from '../schemas/channel_tts_settings.schema.js';
import { PetSettingsSchema } from '../schemas/pet_settings.schema.js';
import { normalizePetTts } from '../server/services/pet_settings.service.js';
import { getMongoDBConnection } from '../utils/databases/mongodb.database.js';
import { standardVoiceFor } from '../utils/tts/kokoro_voices.util.js';

/** Field → value; `ABSENT` means the field does not exist (written as $unset). */
type Values = Record<string, unknown>;
const ABSENT = { $absent: true } as const;
/** `guard`: the stored inputs the new values were derived from; apply also requires them unchanged. */
type Entry = { collection: 'channel_tts_settings' | 'pet_settings' | 'channelextensionitems'; id: string; key: string; previous: Values; next: Values; guard: Values; original: unknown };
type Plan = { version: 1; kind: 'upgrade' | 'downgrade'; database: string; createdAt: string; records: Entry[] };

const isAbsent = (value: unknown) => !!value && typeof value === 'object' && (value as { $absent?: boolean }).$absent === true;
const read = (document: unknown, path: string) => path.split('.').reduce<unknown>((node, key) =>
    node && typeof node === 'object' && key in (node as Record<string, unknown>) ? (node as Record<string, unknown>)[key] : ABSENT, document);
const match = (values: Values) => Object.fromEntries(Object.entries(values).map(([path, value]) => [path, isAbsent(value) ? { $exists: false } : value]));
const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const PIPER_VOICES = { en: 'en_US-ryan-medium', es: 'es_MX-ald-medium' } as const;

function entry(collection: Entry['collection'], document: Record<string, unknown>, key: string, next: Values, inputs: string[]): Entry | null {
    const previous = Object.fromEntries(Object.keys(next).map(path => [path, read(document, path)]));
    const changed = Object.fromEntries(Object.entries(next).filter(([path, value]) => !same(previous[path], value)));
    if (!Object.keys(changed).length) return null;
    const guard = Object.fromEntries(inputs.filter(path => !(path in changed)).map(path => [path, read(document, path)]));
    return { collection, id: String(document._id), key, previous: Object.fromEntries(Object.keys(changed).map(path => [path, previous[path]])),
        next: changed, guard, original: JSON.parse(JSON.stringify(document)) };
}
/** Stored fields a channel's Standard voice is derived from. */
const CHANNEL_INPUTS = ['provider', 'defaultLanguage', 'voices.gender', 'voices.override', 'voices.kokoroDefault'];

async function upgrade(): Promise<Entry[]> {
    const records: Entry[] = [];
    // Only documents that never had the Female / Male choice: a choice saved since the release always wins.
    for (const document of await ChannelTtsSettingsSchema.collection.find({ 'voices.gender': { $exists: false } }).toArray()) {
        const { gender, override } = standardVoiceChoice(document as unknown as Partial<ChannelTtsSettingsData>);
        const record = entry('channel_tts_settings', document, String(document.channelID), { 'voices.gender': gender, 'voices.override': override }, CHANNEL_INPUTS);
        if (record) records.push(record);
    }
    for (const document of await PetSettingsSchema.collection.find({ 'settings.tts.provider': { $in: ['piper', 'xai', 'openrouter'] } }).toArray()) {
        const tts = normalizePetTts(document.settings.tts);
        const record = entry('pet_settings', document, String(document.userId), { 'settings.tts.provider': tts.provider, 'settings.tts.voice': tts.voice }, ['settings.tts.language']);
        if (record) records.push(record);
    }
    return records;
}

async function downgrade(): Promise<Entry[]> {
    const records: Entry[] = [];
    for (const document of await ChannelTtsSettingsSchema.collection.find({}).toArray()) {
        const raw = document as unknown as Partial<ChannelTtsSettingsData>;
        const { gender, override } = standardVoiceChoice(raw);
        const language = raw.defaultLanguage === 'en' ? 'en' : 'es';
        const next: Values = { 'voices.en': PIPER_VOICES.en, 'voices.es': PIPER_VOICES.es };
        if (raw.provider === 'kokoro') next['voices.kokoroDefault'] = standardVoiceFor(language, gender, override, language);
        const record = entry('channel_tts_settings', document, String(document.channelID), next, CHANNEL_INPUTS);
        if (record) records.push(record);
    }
    // DimaFX items saved with a Female / Male choice or a Standard voice id: the older code passed the voice
    // to Piper, so they go back to the channel voice ('').
    for (const document of await mongoose.connection.db!.collection('channelextensionitems').find({ 'tts.voice': { $nin: ['', null, ...Object.values(PIPER_VOICES)] } }).toArray()) {
        const record = entry('channelextensionitems', document, String(document.channelID ?? ''), { 'tts.voice': '' }, ['tts.language']);
        if (record) records.push(record);
    }
    return records;
}

function summary(records: Entry[]) {
    const channels = records.filter(record => record.collection === 'channel_tts_settings');
    const count = (pick: (record: Entry) => string) => channels.reduce<Record<string, number>>((all, record) => {
        const key = pick(record); all[key] = (all[key] ?? 0) + 1; return all;
    }, {});
    return {
        channelSettings: channels.length,
        byProviderAndChoice: count(record => {
            const original = record.original as { provider?: string };
            return `${original.provider ?? '(none)'} -> ${JSON.stringify(record.next)}`;
        }),
        petSettings: records.filter(record => record.collection === 'pet_settings').map(record => ({ previous: record.previous, next: record.next }))
    };
}

async function run(): Promise<void> {
    const [mode, file] = process.argv.slice(2);
    if (!['--plan', '--prepare', '--downgrade', '--apply', '--rollback'].includes(mode) || (mode !== '--plan' && !file)) {
        throw new Error('Expected --plan | --prepare FILE | --downgrade FILE | --apply FILE | --rollback FILE');
    }
    const mongo = await getMongoDBConnection('migrate-standard-tts');
    const database = mongo.connection.db!.databaseName;
    try {
        if (mode === '--plan' || mode === '--prepare' || mode === '--downgrade') {
            const kind = mode === '--downgrade' ? 'downgrade' : 'upgrade';
            const records = kind === 'upgrade' ? await upgrade() : await downgrade();
            if (mode !== '--plan') {
                const plan: Plan = { version: 1, kind, database, createdAt: new Date().toISOString(), records };
                const text = JSON.stringify(plan, null, 2);
                await fs.writeFile(file, text, { flag: 'wx', mode: 0o600 });
                console.log(JSON.stringify({ mode, kind, sha256: createHash('sha256').update(text).digest('hex'), ...summary(records) }));
            } else {
                console.log(JSON.stringify({ mode, kind, dryRun: true, ...summary(records) }));
            }
            return;
        }
        const plan = JSON.parse(await fs.readFile(file, 'utf8')) as Plan;
        if (plan.version !== 1 || plan.database !== database || !Array.isArray(plan.records)) throw new Error('Plan database/version mismatch');
        let changed = 0, unchanged = 0, conflicts = 0;
        for (const record of plan.records) {
            const collection = record.collection === 'channel_tts_settings' ? ChannelTtsSettingsSchema.collection
                : record.collection === 'pet_settings' ? PetSettingsSchema.collection
                : record.collection === 'channelextensionitems' ? mongo.connection.db!.collection('channelextensionitems') : null;
            if (!collection) throw new Error('Unexpected collection in plan');
            const before = mode === '--apply' ? record.previous : record.next;
            const after = mode === '--apply' ? record.next : record.previous;
            const identity = record.collection === 'pet_settings' ? { _id: new Types.ObjectId(record.id), userId: new Types.ObjectId(record.key) }
                : record.collection === 'channel_tts_settings' ? { _id: new Types.ObjectId(record.id), channelID: record.key } : { _id: new Types.ObjectId(record.id) };
            const set = Object.fromEntries(Object.entries(after).filter(([, value]) => !isAbsent(value)));
            const unset = Object.fromEntries(Object.entries(after).filter(([, value]) => isAbsent(value)).map(([path]) => [path, '']));
            // Applying also needs the inputs the plan derived its values from to be unchanged (a newer edit wins).
            const result = await collection.updateOne({ ...identity, ...(mode === '--apply' ? match(record.guard ?? {}) : {}), ...match(before) }, {
                ...(Object.keys(set).length ? { $set: set } : {}), ...(Object.keys(unset).length ? { $unset: unset } : {})
            });
            if (result.matchedCount) changed += 1;
            else if (await collection.countDocuments({ ...identity, ...match(after) })) unchanged += 1;
            else conflicts += 1; // edited since the plan: the newer edit stays
        }
        console.log(JSON.stringify({ mode, kind: plan.kind, changed, unchanged, conflicts }));
        if (conflicts) process.exitCode = 1;
    } finally {
        await mongo.disconnect();
    }
}
run().catch(error => { console.error(error instanceof Error ? error.message : String(error)); process.exit(1); });
