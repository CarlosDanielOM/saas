import { randomUUID } from 'node:crypto';
import type { PipelineStage } from 'mongoose';
import { AstVariablesSchema } from '../schemas/ast_variables.schema.js';
import { canSaveAstVariable } from '../utils/ast_variable_limits.js';
import { getDragonflyClient } from '../utils/databases/dragonfly.database.js';

// Match the parser's read order: a global value (even an empty tombstone)
// wins over the newest trigger-local value for that user and name.
async function activeNames(channelID: string, viewer: boolean, name: string): Promise<string[]> {
    if (!viewer) {
        // Point lookup on the unique scope index, even with many viewer records.
        const hasLegacy = await AstVariablesSchema.exists({
            channelID, userId: '', scopeType: { $ne: 'global' }, scopeName: { $exists: true }
        }).hint({ channelID: 1, scopeType: 1, scopeName: 1, userId: 1 }).maxTimeMS(1500);
        if (!hasLegacy) {
            const row = await AstVariablesSchema.findOne({ channelID, scopeType: 'global', scopeName: 'global', userId: '' })
                .select({ variables: 1 }).maxTimeMS(1500).exec();
            return Array.from(row?.variables ?? []).filter(([, value]) => value !== '').map(([key]) => key);
        }
    }
    const candidates: PipelineStage[] = [
        { $match: {
            channelID,
            userId: viewer ? { $gt: '', $not: /^login:/ } : '',
            $or: [{ scopeType: 'global', scopeName: 'global' }, { scopeType: { $ne: 'global' }, scopeName: { $exists: true } }]
        } },
        { $project: {
            userId: 1, updatedAt: 1, global: { $eq: ['$scopeType', 'global'] },
            entries: { $objectToArray: '$variables' }
        } },
        { $unwind: '$entries' },
        // Only other names can block a write. In particular, do not group
        // thousands of viewers who all have the requested ** name.
        { $match: { 'entries.k': { $ne: name } } }
    ];
    if (viewer) {
        // One conflicting global value is enough to fill the viewer slot.
        // Only a trigger-local hit needs the full tombstone check below.
        const [hit] = await AstVariablesSchema.aggregate<{ global: boolean, entries: { k: string } }>([
            ...candidates, { $match: { 'entries.v': { $ne: '' } } }, { $limit: 1 }
        ]).option({ maxTimeMS: 1500 }).exec();
        if (!hit) return [];
        if (hit.global) return [hit.entries.k];
    }
    const rows = await AstVariablesSchema.aggregate<{ _id: string }>([
        ...candidates,
        { $group: {
            _id: { user: '$userId', name: '$entries.k' },
            value: { $top: { sortBy: { global: -1, updatedAt: -1, _id: -1 }, output: '$entries.v' } }
        } },
        { $match: { value: { $ne: '' } } },
        { $group: { _id: '$_id.name' } },
        { $limit: viewer ? 1 : 3 }
    ]).option({ maxTimeMS: 1500 }).exec();
    return rows.map(row => row._id);
}

// The bot and cron workers can compete for the last slot. Only Free writes
// need serialization. Mongo is authoritative, so no separate quota can drift.
async function checkQuota(channelID: string, viewer: boolean, name: string) {
    const cache = await getDragonflyClient('AST variable quota');
    const key = `ast:quota:${channelID}:${viewer ? 'viewer' : 'channel'}`;
    const token = randomUUID();
    const deadline = Date.now() + 2000;
    while (await cache.set(key, token, { NX: true, EX: 10 }) !== 'OK') {
        if (Date.now() >= deadline) throw new Error('AST variable quota busy');
        await new Promise(resolve => setTimeout(resolve, 10 + Math.random() * 20));
    }
    const release = async () => {
        try {
            await cache.eval("if redis.call('GET',KEYS[1]) == ARGV[1] then return redis.call('DEL',KEYS[1]) end return 0",
                { keys: [key], arguments: [token] });
        } catch (error) {
            // The token expires on its own. A committed write is still successful.
            console.error('Error releasing AST quota lease:', channelID, error);
        }
    };
    try {
        const names = await activeNames(channelID, viewer, name);
        const allowed = canSaveAstVariable(names, name, viewer);
        if (allowed && await cache.get(key) !== token) throw new Error('AST variable quota lease lost');
        return { allowed, release };
    } catch (error) {
        await release();
        throw error;
    }
}

// A burst of check-ins can share one in-flight check. Stop accepting joiners
// when the decision arrives. Keep the lease until every individual save settles.
const pending = new Map<string, { check: ReturnType<typeof checkQuota>, writers: number }>();

export async function saveFreeVariable(
    channelID: string, viewer: boolean, name: string, save: () => Promise<boolean>
): Promise<boolean> {
    const key = JSON.stringify([channelID, viewer, name]);
    let batch = pending.get(key);
    if (!batch) {
        const check = checkQuota(channelID, viewer, name).finally(() => pending.delete(key));
        batch = { check, writers: 0 };
        pending.set(key, batch);
    }
    batch.writers++;
    const { allowed, release } = await batch.check;
    try {
        return allowed && await save();
    } finally {
        if (--batch.writers === 0) await release();
    }
}
