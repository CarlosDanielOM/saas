// Keeps the receiver's Twitch type lists in step with the bot without importing TypeScript.
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs/promises';
import { DURABLE_TYPES, PROTECTED_TYPES, ORDINARY_TYPES } from '../src/twitch.mjs';

const src = new URL('../../../dimabot/src/', import.meta.url);
const read = (file) => fs.readFile(new URL(file, src), 'utf8');
function keysOf(text, constName) {
    const start = text.indexOf(`${constName} = {`);
    assert.ok(start >= 0, `${constName} not found`);
    const body = text.slice(start, text.indexOf('}', start));
    return [...body.matchAll(/'([a-z_.]+)'\s*:/g)].map((m) => m[1]);
}

test('DURABLE_TYPES equals the keys of the bot\'s TWITCH_DOMAIN_EVENT_TYPES (isDurableTwitchEventsubType)', async () => {
    const contracts = await read('domain_events/domain_event_contracts.ts');
    const block = contracts.slice(contracts.indexOf('export const TWITCH_DOMAIN_EVENT_TYPES = {'), contracts.indexOf('} as const;', contracts.indexOf('export const TWITCH_DOMAIN_EVENT_TYPES = {')));
    const spreads = [...block.matchAll(/\.\.\.([A-Z_]+)/g)].map((m) => m[1]);
    assert.deepEqual(spreads.sort(), ['AD_BREAK_EVENT_TYPES', 'HYPE_TRAIN_EVENT_TYPES', 'INTERACTION_EVENT_TYPES', 'TWITCH_GOAL_EVENT_TYPES']);
    const direct = [...block.matchAll(/'([a-z_.]+)'\s*:/g)].map((m) => m[1]);
    const interaction = keysOf(await read('overlays/interaction-model.ts'), 'INTERACTION_EVENT_TYPES');
    const live = await read('overlays/live-events-model.ts');
    const goals = keysOf(await read('goals/twitch.ts'), 'TWITCH_GOAL_EVENT_TYPES');
    const expected = new Set([...direct, ...interaction, ...keysOf(live, 'HYPE_TRAIN_EVENT_TYPES'), ...keysOf(live, 'AD_BREAK_EVENT_TYPES'), ...goals]);
    assert.deepEqual([...DURABLE_TYPES].sort(), [...expected].sort());
});

test('every type the bot subscribes to or handles is classified', async () => {
    const files = ['utils/eventsub.ts', 'handlers/eventsub.handler.ts'];
    const seen = new Set();
    for (const file of files) for (const m of (await read(file)).matchAll(/'((?:channel|stream|user|automod)\.[a-z_.]+[a-z])'/g)) seen.add(m[1]);
    const unclassified = [...seen].filter((type) => !PROTECTED_TYPES.has(type) && !ORDINARY_TYPES.has(type));
    // Unclassified types are stored as unknown (safe), but the list should stay deliberate.
    assert.deepEqual(unclassified, []);
    for (const type of PROTECTED_TYPES) assert.ok(!ORDINARY_TYPES.has(type), type);
});
