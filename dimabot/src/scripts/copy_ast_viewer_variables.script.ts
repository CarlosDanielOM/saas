// One-time, additive release step. Dry-run first, then --apply <digest> after
// all writers use IDs. No update, deletion or runtime fallback to login rows.
import { createHash } from 'node:crypto';
import { pathToFileURL } from 'node:url';
import { MongoClient, type Db } from 'mongodb';
import { createClient } from 'redis';
import { cacheConnectionOptions } from '../utils/databases/redis_connection.js';

type Account = { id: string; login: string; created_at: string };
type Row = {
    channelID: string; scopeType: string; scopeName: string; userId: string; userLogin: string;
    variables: Record<string, string>; createdAt: Date; updatedAt: Date;
};

export async function copyAstViewers(db: Db, lookup: (logins: string[]) => Promise<Account[]>, apply?: string) {
    const variables = db.collection<Row>('astvariables');
    const rows = await variables.find({
        scopeType: 'global', scopeName: 'global', userId: /^login:/,
        userLogin: /^[a-z0-9_]{1,25}$/, updatedAt: { $lt: new Date('2026-12-13T00:00:00Z') }
    }).sort({ _id: 1 }).limit(101).toArray();
    if (rows.length > 100) throw Error('Unexpected legacy cohort');
    const accounts = rows.length ? await lookup([...new Set(rows.map(r => r.userLogin))]) : [];
    const plan: Row[] = [];
    for (const row of rows) {
        const account = accounts.find(u => u.login === row.userLogin);
        if (!account || !/^\d+$/.test(account.id) || row.userId !== 'login:' + row.userLogin
            || !(new Date(account.created_at) <= row.createdAt) || !(row.createdAt <= row.updatedAt)) continue;
        const matches = await db.collection('follow_relationship_ledgers').find({
            platform: 'twitch', followed_id: row.channelID, follower_login: row.userLogin
        }, { maxTimeMS: 2000 }).limit(2).toArray();
        const [follow] = matches;
        if (matches.length !== 1 || follow.follower_id !== account.id || follow.status !== 'active'
            || !(follow.followed_at <= row.createdAt && follow.updated_at >= row.updatedAt)) continue;
        const { channelID, scopeType, scopeName, createdAt, updatedAt } = row;
        const target = { channelID, scopeType, scopeName, userId: account.id };
        if (await variables.findOne(target)) continue;
        plan.push({ ...target, userLogin: 'id:' + account.id, variables: row.variables, createdAt, updatedAt });
    }
    const digest = createHash('sha256').update(JSON.stringify(plan)).digest('hex');
    if (apply !== undefined && apply !== digest) throw Error('Plan changed, repeat dry run');
    let inserted = 0;
    if (apply) {
        for (const target of plan) {
            // Both unique indexes stay in force. A concurrent insert stops the copy.
            await variables.insertOne(target);
            inserted++;
        }
    }
    return { candidates: rows.length, eligible: plan.length, inserted, digest };
}

async function lookupAccounts(logins: string[]): Promise<Account[]> {
    const cache = createClient(cacheConnectionOptions());
    await cache.connect();
    const token = await cache.get('app:twitch:token').finally(() => cache.quit());
    if (!token || !process.env.CLIENT_ID) throw Error('No cached Twitch credentials');
    const query = new URLSearchParams(logins.map(login => ['login', login]));
    const response = await fetch('https://api.twitch.tv/helix/users?' + query, {
        headers: { 'Client-Id': process.env.CLIENT_ID, Authorization: 'Bearer ' + token },
        signal: AbortSignal.timeout(5000)
    });
    if (!response.ok) throw Error('Twitch lookup failed');
    return (await response.json()).data;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
    const args = process.argv.slice(2);
    if (args.length && (args.length !== 2 || args[0] !== '--apply' || !/^[a-f0-9]{64}$/.test(args[1]))) {
        throw Error('Usage: copy_ast_viewer_variables.script.js [--apply DIGEST]');
    }
    const client = new MongoClient(process.env.MONGO_URI!);
    try {
        await client.connect();
        console.log(await copyAstViewers(client.db(), lookupAccounts, args[1]));
    } finally {
        await client.close();
    }
}
