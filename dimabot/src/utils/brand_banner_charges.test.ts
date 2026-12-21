// The logo banner discount on charges that are sent after the work: clip analyses (snapshotted when the streamer
// queues them) and chat protection reviews (decided when the review runs). Real runner, queue input and worker;
// only storage, the cache, the provider and Polar are faked.
import assert from 'node:assert/strict';
import { beforeEach, mock, test } from 'node:test';

const VERIFIED = '{"since":1,"sceneId":"s","design":"01"}';
let banner: string | null = null;
const reads: string[] = [];
const ingest = mock.fn(async (_event: Record<string, any>) => ({ error: false }));
const enqueue = mock.fn(async (job: Record<string, any>) => ({ enqueued: true, message: 'queued', job: { id: 'j', ...job } }));
const chain = (value: unknown) => {
    const query: Record<string, any> = {};
    for (const step of ['select', 'sort', 'limit', 'maxTimeMS']) query[step] = () => query;
    query.lean = () => Object.assign(Promise.resolve(value), { exec: async () => value });
    query.exec = async () => value;
    return query;
};
const owner = { plan_tier: 'pro', polar_sh_customer_id: 'customer', accounts: [{ type: 'twitch', id: '42', name: 'streamer' }] };
let decision: Record<string, any> | null = null;
const updates: Array<Record<string, any>> = [];
let recommendation: Record<string, any> | null = null;

mock.module('./databases/dragonfly.database.js', { namedExports: { getDragonflyClient: async () => ({ get: async (key: string) => { reads.push(key); return banner; } }) } });
mock.module('./logger.js', { namedExports: { error: async () => {}, warn: async () => {}, info: async () => {}, debug: async () => {} } });
mock.module('./polarsh.js', { namedExports: { ingestPolarSHEvent: ingest } });
mock.module('./billing.js', { namedExports: { isAiCreditsExhausted: async () => false, getAiCredits: async () => ({ available: true, status: 'available', balance: 5 }) } });
mock.module('./cron_jobs_queue.js', { namedExports: { enqueueCronJob: enqueue, getCronJobDedupeKey: (token: string) => token } });
mock.module('../schemas/users.schema.js', { defaultExport: { findOne: () => chain(owner) } });
mock.module('../schemas/clip_recommendation.schema.js', { namedExports: { ClipRecommendationSchema: { findOne: () => chain(recommendation) } } });
mock.module('../schemas/clip_recommendation_config.schema.js', { namedExports: { ClipRecommendationConfigSchema: { updateOne: async () => ({}) } } });
mock.module('../schemas/moderation_decision.schema.js', { namedExports: { ModerationDecision: {
    findOneAndUpdate: () => chain(decision),
    updateOne: async (_filter: unknown, update: { $set: Record<string, any> }) => { updates.push(update.$set); return { modifiedCount: 1 }; },
    updateMany: async () => ({}),
    find: () => chain(decision ? [decision] : []),
} } });
process.env.OPENROUTER_API_KEY = 'test';

const { ChannelModerationSettingsSchema } = await import('../schemas/channel_moderation_settings.schema.js');
mock.method(ChannelModerationSettingsSchema, 'findOne', () => chain({ settingsVersion: 0, spamProtection: { enabled: true, categories: ['ads'], reviewAllMessages: true } }));
const { clipRecommendationChargeCredits, runVodClipRecommendationWorkflow } = await import('./ai/clip_recommendations/vod_clip_recommendation_runner.js');
const { enqueueClipRecommendationJob } = await import('./ai/clip_recommendations/clip_recommendations_queue.js');
const { processNextSemanticDecision, maintainSemanticDecisions } = await import('./moderation/semantic_worker.js');
const { SPAM_RULE_ID } = await import('./moderation/spam.js');

beforeEach(() => { banner = null; reads.length = 0; updates.length = 0; ingest.mock.resetCalls(); enqueue.mock.resetCalls(); });

test('a clip analysis keeps the snapshot only when the streamer queued it', async () => {
    const job = { channelID: '42', vodUrl: 'https://www.twitch.tv/videos/1' };
    for (const [source, brandBannerEligible, expected] of [
        ['manual', true, true], ['manual', false, false], ['manual', undefined, false], ['stream_offline', true, false],
    ] as const) {
        await enqueueClipRecommendationJob({ ...job, source, brandBannerEligible });
        assert.equal(enqueue.mock.calls.at(-1)!.arguments[0].data.brandBannerEligible, expected, `${source} ${brandBannerEligible}`);
    }
});

test('a clip analysis is charged from its stored snapshot at list price input, whatever the banner does now', async () => {
    assert.equal(clipRecommendationChargeCredits({ costCredits: 2750, brandBannerEligible: true }), 2475);
    assert.equal(clipRecommendationChargeCredits({ costCredits: 2750, brandBannerEligible: false }), 2750);
    for (const [stored, live] of [[true, null], [false, VERIFIED], [undefined, VERIFIED]] as const) {
        banner = live;
        ingest.mock.resetCalls();
        recommendation = { _id: 'rec', channelID: '42', queueJobID: 'job', status: 'completed', analysisCompletedAt: new Date(), billingStatus: 'pending',
            costCredits: 2750, brandBannerEligible: stored, notificationStatus: 'pending', candidates: [], save: async () => {} };
        const result = await runVodClipRecommendationWorkflow({ channelID: '42', vodUrl: 'https://www.twitch.tv/videos/1', source: 'manual', queueJobID: 'job', recoveryOnly: true },
            { notify: async () => {} });
        assert.equal(result.message, 'Clip recommendation billing recovered');
        const event = ingest.mock.calls[0].arguments[0];
        assert.equal(event.cost, 2.75);
        assert.deepEqual(event.discount, { mode: 'apply', eligible: stored === true });
    }
    assert.deepEqual(reads, [], 'never looked up when charging');
});

test('a chat protection review decides the discount when it runs, and only for a price it can lower', async context => {
    let tokens = 0;
    context.mock.method(globalThis, 'fetch', async () => new Response(JSON.stringify({
        answers: Object.fromEntries(['ads', 'unsafe', 'violation'].map(key => [key, { type: 'noul', noul: 0.01 }])),
        usage: { cost: 0.0001, input_tokens: tokens },
    }), { status: 200 }));
    for (const [inputTokens, live, credits, lookups, eligible] of [
        [1_500, VERIFIED, 7, 0, false], [3_000, VERIFIED, 13, 1, true], [3_000, null, 13, 1, false],
    ] as const) {
        tokens = inputTokens; banner = live; reads.length = 0; updates.length = 0; ingest.mock.resetCalls();
        decision = { _id: 'd', channelID: '42', messageID: 'm', userID: '7', userLogin: 'viewer', username: 'Viewer', ruleID: SPAM_RULE_ID, reviewSource: 'spam_continuous',
            settingsVersion: 0, deadline: new Date(Date.now() + 4_000), messageText: 'hola', context: [], rule: { id: SPAM_RULE_ID, semantic: { categories: ['ads'], broadcasterLogin: 'streamer' } } };
        assert.equal(await processNextSemanticDecision(), true);
        const saved = updates[0];
        assert.equal(saved.charge?.credits, credits, JSON.stringify(saved));
        assert.equal(saved.charge.brandBannerEligible, eligible);
        assert.deepEqual(reads, Array(lookups).fill('twitch:42:brand-banner:verified'));
        // The charge goes out later: list price in, with the answer from the review.
        banner = live ? null : VERIFIED;
        decision = { ...decision, ...saved };
        await maintainSemanticDecisions();
        const event = ingest.mock.calls[0].arguments[0];
        assert.equal(event.cost, saved.charge.billableCostUSD);
        assert.deepEqual(event.discount, { mode: 'apply', eligible });
        assert.equal(reads.length, lookups);
    }
    // An included review is never discounted, whatever was stored.
    ingest.mock.resetCalls();
    decision = { ...decision, cost: 0.0001, charge: { status: 'pending', credits: 0, externalID: 'moderation:d', customerID: 'customer', brandBannerEligible: true } };
    await maintainSemanticDecisions();
    assert.equal(ingest.mock.calls[0].arguments[0].chargeCredits, false);
    assert.deepEqual(ingest.mock.calls[0].arguments[0].discount, { mode: 'apply', eligible: false });
});
