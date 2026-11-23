import assert from 'node:assert/strict';
import test from 'node:test';
import { getChatRetentionPlanFromSubscriptions, getChatRetentionPlanTier, subscriptionKeepsChatRetention, type ChatRetentionLookup, type ChatRetentionSubscription } from '../../../billing.js';
import { PRODUCT_IDS } from '../../../referral.js';
import {
    CHAT_LOG_RETENTION_DAYS, applyChannelRetention, listChatLogChannels, nextUtcMidnight, processRetentionChannel, retentionCutoffUnix
} from './chat_log_retention.qdrant.js';

const now = new Date('2026-12-10T00:00:00Z');
const daysAgo = (days: number) => new Date(now.getTime() - days * 86_400_000).toISOString();
const inDays = (days: number) => new Date(now.getTime() + days * 86_400_000).toISOString();
const sub = (overrides: Partial<ChatRetentionSubscription>): ChatRetentionSubscription => ({
    id: 'sub-1', status: 'active', product_id: PRODUCT_IDS.PRO, ended_at: null, ends_at: null, current_period_end: inDays(20), ...overrides
});
const user = (overrides: Record<string, unknown> = {}) => ({
    plan_tier: 'free' as const, plan_tier_until: null, polar_sh_customer_id: 'customer-1', ...overrides
});

test('a past-due subscription keeps its tier through the grace month while plan_tier already says free', async () => {
    // Day 10 of a past-due payment: Polar revoked the benefits after two days, so plan_tier is free,
    // but the subscription has not ended.
    const pastDue = sub({ status: 'past_due', current_period_end: daysAgo(10) });
    assert.equal(subscriptionKeepsChatRetention(pastDue, now), true);
    assert.equal(await getChatRetentionPlanTier(user(), now, async () => [pastDue]), 'pro');
});

test('paying again (for example on day 15) keeps the tier: the subscription is active again', async () => {
    const paidAgain = sub({ status: 'active', current_period_end: inDays(30) });
    assert.equal(await getChatRetentionPlanTier(user({ plan_tier: 'pro' }), now, async () => [paidAgain]), 'pro');
});

test('a subscription that has ended drops to free', async () => {
    const endedPastDue = sub({ status: 'past_due', ended_at: daysAgo(1) });
    const canceledEnded = sub({ status: 'canceled', ended_at: daysAgo(3), ends_at: daysAgo(3) });
    const canceledPeriodOver = sub({ status: 'canceled', ends_at: daysAgo(1), current_period_end: daysAgo(1) });
    const activeCancellationPassed = sub({ status: 'active', ends_at: daysAgo(1) });
    for (const subscription of [endedPastDue, canceledEnded, canceledPeriodOver, activeCancellationPassed]) {
        assert.equal(subscriptionKeepsChatRetention(subscription, now), false, subscription.status);
    }
    assert.equal(await getChatRetentionPlanTier(user(), now, async () => [endedPastDue, canceledEnded]), 'free');
    for (const status of ['unpaid', 'incomplete', 'incomplete_expired']) {
        assert.equal(subscriptionKeepsChatRetention(sub({ status }), now), false, status);
    }
});

test('a canceled subscription keeps its tier until the paid period ends', () => {
    assert.equal(subscriptionKeepsChatRetention(sub({ status: 'canceled', ends_at: inDays(5) }), now), true);
    assert.equal(subscriptionKeepsChatRetention(sub({ status: 'canceled', ends_at: null, current_period_end: inDays(5) }), now), true);
    assert.equal(subscriptionKeepsChatRetention(sub({ status: 'active', ends_at: inDays(5) }), now), true);
    assert.equal(subscriptionKeepsChatRetention(sub({ status: 'trialing', product_id: PRODUCT_IDS.PREMIUM }), now), true);
});

test('pro -> premium on a live subscription applies at once', async () => {
    const changed = sub({ status: 'active', product_id: PRODUCT_IDS.PREMIUM });
    assert.equal(await getChatRetentionPlanTier(user({ plan_tier: 'premium' }), now, async () => [changed]), 'premium');
    // The highest tier among live subscriptions wins.
    assert.equal(getChatRetentionPlanFromSubscriptions([changed, sub({ id: 'sub-2', status: 'past_due' })], now), 'pro');
    assert.equal(getChatRetentionPlanFromSubscriptions([sub({ product_id: PRODUCT_IDS.FREE })], now), 'free');
});

test('a plan set by Polar never counts on its own: stale Mongo data cannot hold back a live downgrade', async () => {
    const premium = sub({ status: 'active', product_id: PRODUCT_IDS.PREMIUM });
    const stale = user({ plan_tier: 'pro', polar_plan_event_key: 'polar-webhook:1' });
    assert.equal(await getChatRetentionPlanTier(stale, now, async () => [premium]), 'premium');
    assert.equal(await getChatRetentionPlanTier(stale, now, async () => []), 'free', 'Polar-set plan with no live subscription');
});

test('a user not linked to a Polar customer is looked up by external ID', async () => {
    const lookups: ChatRetentionLookup[] = [];
    const unlinked = { _id: 'mongo-user-1', plan_tier: 'free' as const, plan_tier_until: null, polar_sh_customer_id: null as unknown as string };
    const tier = await getChatRetentionPlanTier(unlinked, now, async (lookup) => { lookups.push(lookup); return [sub({ status: 'past_due' })]; });
    assert.equal(tier, 'pro');
    assert.deepEqual(lookups.slice(), [{ externalCustomerId: 'mongo-user-1' }]);
    await assert.rejects(getChatRetentionPlanTier(unlinked, now, async () => { throw new Error('Polar down'); }), /Polar down/);
    await getChatRetentionPlanTier(user(), now, async (lookup) => { lookups.push(lookup); return []; });
    assert.deepEqual(lookups.at(-1), { customerId: 'customer-1' });
});

test('the stored plan still counts while valid (tiers granted outside Polar), never alone below Polar', async () => {
    assert.equal(await getChatRetentionPlanTier(user({ plan_tier: 'pro', polar_sh_customer_id: null }), now), 'pro');
    assert.equal(await getChatRetentionPlanTier(user({ plan_tier: 'pro', plan_tier_until: new Date(daysAgo(1)), polar_sh_customer_id: null }), now), 'free');
    assert.equal(await getChatRetentionPlanTier(user({ plan_tier: 'premium', plan_tier_until: new Date(inDays(3)) }), now, async () => []), 'premium');
    assert.equal(await getChatRetentionPlanTier(null, now), 'free', 'a channel with no known user is free');
});

test('a Polar failure is thrown, never read as free', async () => {
    await assert.rejects(getChatRetentionPlanTier(user({ plan_tier: 'free' }), now, async () => { throw new Error('Polar down'); }), /Polar down/);
});

test('cutoffs, schedule and deletion per tier', async () => {
    assert.deepEqual(CHAT_LOG_RETENTION_DAYS, { free: 15, premium: 45, pro: 120 });
    const nowUnix = now.getTime() / 1000;
    assert.equal(retentionCutoffUnix('free', now), nowUnix - 15 * 86_400);
    assert.equal(retentionCutoffUnix('pro', now), nowUnix - 120 * 86_400);
    assert.equal(nextUtcMidnight(new Date('2026-12-09T23:59:59.900Z')).toISOString(), '2026-12-10T00:00:00.000Z');
    assert.equal(nextUtcMidnight(new Date('2026-12-10T00:00:00.000Z')).toISOString(), '2026-12-11T00:00:00.000Z');

    const calls: Array<[string, unknown]> = [];
    const client = {
        facet: async (_: string, args: unknown) => { calls.push(['facet', args]); return { hits: [{ value: 'b', count: 1 }, { value: 'a', count: 3 }, { value: '', count: 1 }] }; },
        count: async (_: string, args: { filter?: unknown }) => { calls.push(['count', args]); return { count: JSON.stringify(args).includes('"a"') ? 3 : 0 }; },
        delete: async (_: string, args: unknown) => { calls.push(['delete', args]); return { status: 'completed' as const, operation_id: 1 }; },
    };
    assert.deepEqual(await listChatLogChannels(client as never), { channels: ['a', 'b'], truncated: false });

    const deleted = await applyChannelRetention(client as never, 'a', 'premium', now);
    assert.deepEqual(deleted, { channelID: 'a', tier: 'premium', cutoff: nowUnix - 45 * 86_400, deleted: 3 });
    const deleteCall = calls.find(([name]) => name === 'delete')?.[1] as { wait: boolean; filter: unknown };
    assert.equal(deleteCall.wait, true);
    assert.deepEqual(deleteCall.filter, { must: [
        { key: 'channel_id', match: { value: 'a' } }, { key: 'timestamp', range: { lt: nowUnix - 45 * 86_400 } }
    ] });

    calls.length = 0;
    assert.equal((await applyChannelRetention(client as never, 'b', 'free', now)).deleted, 0);
    assert.deepEqual(calls.map(([name]) => name), ['count'], 'nothing to delete: no delete request');
});

test('a channel whose tier cannot be resolved is skipped without touching Qdrant', async () => {
    let touched = false;
    const client = { facet: async () => ({ hits: [] }), count: async () => { touched = true; return { count: 9 }; }, delete: async () => { touched = true; } };
    const outcome = await processRetentionChannel(client as never, 'a', now, async () => { throw new Error('Mongo unreachable'); });
    assert.equal(outcome.result, undefined);
    assert.match(outcome.skipped || '', /^tier: Error/);
    assert.equal(touched, false);

    const failing = { ...client, count: async () => { throw new Error('connection refused'); } };
    assert.match((await processRetentionChannel(failing as never, 'a', now, async () => 'pro')).skipped || '', /^qdrant: /);
});

test('Polar subscriptions are read from every page; a malformed or failed page throws', async (t) => {
    const original = globalThis.fetch, token = process.env.POLARSH_OAT, base = process.env.POLARSH_API_BASE_URL;
    process.env.POLARSH_OAT = 'test-token';
    process.env.POLARSH_API_BASE_URL = 'http://polar.test';
    t.after(() => {
        globalThis.fetch = original;
        if (token === undefined) delete process.env.POLARSH_OAT; else process.env.POLARSH_OAT = token;
        if (base === undefined) delete process.env.POLARSH_API_BASE_URL; else process.env.POLARSH_API_BASE_URL = base;
    });
    const requested: string[] = [];
    const pages: Record<string, unknown> = {
        '1': { items: [sub({ id: 'a', status: 'canceled', ended_at: daysAgo(40) })], pagination: { total_count: 2, max_page: 2 } },
        '2': { items: [sub({ id: 'b', status: 'past_due' })], pagination: { total_count: 2, max_page: 2 } },
    };
    globalThis.fetch = (async (input: string | URL) => {
        const url = new URL(String(input));
        requested.push(url.search);
        return new Response(JSON.stringify(pages[url.searchParams.get('page') || '']), { status: 200 });
    }) as typeof fetch;
    assert.equal(await getChatRetentionPlanTier(user(), now), 'pro', 'the live subscription on page 2 counts');
    assert.equal(requested.length, 2);
    assert.match(requested[0], /customer_id=customer-1/);

    pages['2'] = { items: 'not a list' };
    await assert.rejects(getChatRetentionPlanTier(user(), now), /malformed/);
    pages['1'] = { items: [{}], pagination: { max_page: null } };
    await assert.rejects(getChatRetentionPlanTier(user(), now), /malformed/, 'missing pagination and an empty subscription never resolve to free');
    pages['1'] = { items: [sub({ ends_at: 'not a date' })], pagination: { total_count: 1, max_page: 1 } };
    await assert.rejects(getChatRetentionPlanTier(user(), now), /malformed/);
    globalThis.fetch = (async () => new Response('down', { status: 503 })) as unknown as typeof fetch;
    await assert.rejects(getChatRetentionPlanTier(user(), now));
});

test('the channel listing pages past the facet limit by excluding channels already listed', async () => {
    const all = ['a', 'b', 'c', 'd', 'e'];
    const filters: unknown[] = [];
    const client = { facet: async (_: string, args: { limit: number; filter?: { must: Array<{ match: { except: string[] } }> } }) => {
        filters.push(args.filter);
        const except = new Set(args.filter?.must[0].match.except ?? []);
        return { hits: all.filter((value) => !except.has(value)).slice(0, args.limit).map((value) => ({ value, count: 1 })) };
    } };
    assert.deepEqual(await listChatLogChannels(client as never, 2), { channels: all, truncated: false });
    assert.equal(filters.length, 3);
    assert.deepEqual((filters[2] as { must: Array<{ key: string; match: { except: string[] } }> }).must[0], { key: 'channel_id', match: { except: ['a', 'b', 'c', 'd'] } });
});

test('a linked user is looked up by external ID and by customer; subscriptions are merged', async () => {
    const lookups: ChatRetentionLookup[] = [];
    const linked = { ...user(), _id: 'mongo-user-2' };
    const tier = await getChatRetentionPlanTier(linked, now, async (lookup) => {
        lookups.push(lookup);
        return 'externalCustomerId' in lookup ? [sub({ id: 'x', status: 'past_due' })] : [];
    });
    assert.equal(tier, 'pro', 'a subscription under the external ID counts even when the linked customer has none');
    assert.deepEqual(lookups.slice(), [{ externalCustomerId: 'mongo-user-2' }, { customerId: 'customer-1' }]);
});

test('the channel listing stops when Qdrant returns nothing new, and never lists blank values', async () => {
    let calls = 0;
    const stubborn = { facet: async () => { calls++; return { hits: [{ value: 'a', count: 2 }, { value: ' ', count: 1 }] }; } };
    assert.deepEqual(await listChatLogChannels(stubborn as never, 2), { channels: ['a'], truncated: false });
    assert.equal(calls, 2);
});
