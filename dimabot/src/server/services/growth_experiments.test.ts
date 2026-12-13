import assert from 'node:assert/strict';
import test from 'node:test';
import { assignExperiment } from './growth_experiments.js';
import { createGrowthIds } from '../../utils/growth/events.js';

const env = { GROWTH_URL: 'http://dima-growth:3212', GROWTH_PRODUCT_KEY: 'p'.repeat(48), GROWTH_HMAC_KEY: 'h'.repeat(48) };
const name = 'onboarding_checklist_v1';
const owner = 'private-test-owner';

test('assignment sends no raw identity and only the explicit exposure records a view', async () => {
    const calls: string[] = [];
    const assign = await assignExperiment(owner, name, env, async (url, options) => {
        calls.push(String(url));
        assert.equal(options?.method, 'POST');
        assert.equal(options?.redirect, 'error');
        assert.ok(options?.signal);
        const headers = new Headers(options.headers);
        assert.equal(headers.get('Authorization'), 'Bearer ' + env.GROWTH_PRODUCT_KEY);
        assert.equal(headers.get('X-Creator-Ref'), createGrowthIds(env.GROWTH_HMAC_KEY).creatorRef(owner));
        assert.deepEqual(JSON.parse(String(options.body)), { name });
        return Response.json({ variant: 'treatment', exposed: calls.length > 1 });
    });
    assert.ok(assign);
    assert.deepEqual(calls, [env.GROWTH_URL + '/v1/experiments/assign']);
    assert.equal(assign.variant, 'treatment');
    assert.equal(await assign.recordExposure(), true);
    assert.equal(calls[1], env.GROWTH_URL + '/v1/experiments/expose');
});

test('disabled experiments, unexpected responses and network errors preserve defaults', async () => {
    for (const data of [{variant:null,exposed:false}, {variant:'other',exposed:true}, {variant:'control'}, null]) {
        assert.equal(await assignExperiment(owner, name, env, async () => Response.json(data)), null);
    }
    assert.equal(await assignExperiment(owner, name, env, async () => { throw Error('offline'); }), null);
    let requests = 0;
    for (const settings of [{}, {...env,GROWTH_URL:'https://example.test'}, {...env,GROWTH_PRODUCT_KEY:env.GROWTH_HMAC_KEY}]) {
        assert.equal(await assignExperiment(owner, name, settings, async () => {requests++; return Response.json({});}), null);
    }
    assert.equal(requests, 0);
    const assigned = await assignExperiment(owner, name, env, async url => String(url).endsWith('/assign')
        ? Response.json({variant:'control',exposed:false}) : Response.json({variant:null,exposed:false}));
    assert.equal(await assigned?.recordExposure(), false);
});
