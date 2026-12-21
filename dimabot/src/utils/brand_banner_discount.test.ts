import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';

import {
    brandBannerDiscountCanSave, brandBannerDiscountedCredits, brandBannerDiscountMetadata, brandBannerVerifiedKey,
    readBrandBannerEligible, resolveBrandBannerDiscount, type BrandBannerDiscountInput,
} from './brand_banner_discount.js';

// The same table runs in Go (cron-go-trio/internal/billing/discount_test.go).
const vectors = JSON.parse(readFileSync(new URL('./brand_banner_discount.vectors.json', import.meta.url), 'utf8')) as {
    discounted: Array<[number, number]>;
    resolve: Array<{ name: string; credits: number; discount: BrandBannerDiscountInput; credits_after: number; list: number | null }>;
};

test('the discount is ceil(credits × 9 / 10) in integer maths, shared with Go', () => {
    assert.ok(vectors.discounted.length > 20);
    for (const [credits, expected] of vectors.discounted) {
        assert.equal(brandBannerDiscountedCredits(credits), expected, `credits ${credits}`);
        assert.equal(brandBannerDiscountCanSave(credits), expected < credits, `can save ${credits}`);
    }
    // Every credit count up to 10 000 against exact BigInt maths.
    for (let credits = 1; credits <= 10_000; credits++) {
        const exact = Number((BigInt(credits) * 9n + 9n) / 10n);
        assert.equal(brandBannerDiscountedCredits(credits), exact, `credits ${credits}`);
    }
});

test('only positive whole credits are discounted; anything else comes back unchanged', () => {
    for (const credits of [0, -1, -25_000, 1.5, Number.NaN, Number.POSITIVE_INFINITY, Number.MAX_SAFE_INTEGER]) {
        assert.equal(Object.is(brandBannerDiscountedCredits(credits), credits), true, String(credits));
    }
});

test('resolve follows the shared table: a label only when it saves, never twice', () => {
    for (const row of vectors.resolve) {
        const result = resolveBrandBannerDiscount(row.credits, row.discount);
        assert.equal(result.credits, row.credits_after, row.name);
        assert.equal(result.listCredits ?? null, row.list, row.name);
        const metadata = brandBannerDiscountMetadata(result);
        if (row.list === null) assert.deepEqual(metadata, {}, row.name);
        else assert.deepEqual(metadata, { discount: 'brand_banner', discount_bps: 1000, credits_list: row.list }, row.name);
    }
    assert.deepEqual(resolveBrandBannerDiscount(30, undefined), { credits: 30 });
    // Applying the result again as preapplied keeps it as it is (the voice worker re-sending a parked line).
    const once = resolveBrandBannerDiscount(2750, { mode: 'apply', eligible: true });
    assert.deepEqual(resolveBrandBannerDiscount(once.credits, { mode: 'preapplied', listCredits: once.listCredits! }), once);
    // A truthy non-boolean never counts as eligible.
    assert.deepEqual(resolveBrandBannerDiscount(30, { mode: 'apply', eligible: 'yes' as unknown as boolean }), { credits: 30 });
});

test('eligibility is one GET of the verifier key and fails closed', async () => {
    const gets: string[] = [];
    const cache = (value: string | null | Error) => ({
        async get(key: string) { gets.push(key); if (value instanceof Error) throw value; return value; },
    });
    assert.equal(brandBannerVerifiedKey('42'), 'twitch:42:brand-banner:verified');
    assert.equal(await readBrandBannerEligible('42', cache('{"since":1,"sceneId":"s","design":"01"}')), true);
    assert.deepEqual(gets, ['twitch:42:brand-banner:verified']);
    assert.equal(await readBrandBannerEligible('42', cache(null)), false);
    assert.equal(await readBrandBannerEligible('42', cache('')), false);
    assert.equal(await readBrandBannerEligible('42', cache(new Error('valkey down'))), false);
    gets.length = 0;
    for (const channel of ['', undefined, null, 'a:b', 'x'.repeat(65)]) {
        assert.equal(await readBrandBannerEligible(channel, cache('{}')), false);
    }
    assert.deepEqual(gets, []);
});
