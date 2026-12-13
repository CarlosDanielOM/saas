import '@angular/compiler';
import { describe, expect, it } from 'vitest';

import {
  ACQUISITION_SOURCES,
  GROWTH_VISITOR_MAX_AGE_MS,
  buildAcquisitionPayload,
  classifyAcquisitionSource,
  isAcquisitionLandingPath,
  isValidVisitor,
  parseStoredVisitor,
  privacySignalsOptOut,
  visitorFromBytes
} from './growth-signals';
import {
  applyGrowthChoice,
  choicesLostWithoutAnalytics,
  normalizeGrowthPreferences,
  parseGrowthPreferences,
  type GrowthPreferences
} from './growth-preferences';

const base = { referrer: '', search: '', ownHost: 'domdimabot.com', hasPendingReferral: false };

describe('growth acquisition helpers', () => {
  it('counts only the public landing paths', () => {
    expect(['/', '/es', '/es/'].every(isAcquisitionLandingPath)).toBe(true);
    expect(['/login', '/mocks/dev/landing', '/mock/1', '/cdom201/dashboard', '/es/vs', '/overlays/x', '/vs'].some(isAcquisitionLandingPath)).toBe(false);
  });

  it('makes 32 lowercase hex visitors and rejects anything else', () => {
    const id = visitorFromBytes(new Uint8Array(16).fill(171));
    expect(id).toBe('ab'.repeat(16));
    expect(isValidVisitor(id)).toBe(true);
    expect(isValidVisitor('AB'.repeat(16))).toBe(false);
    expect(isValidVisitor('ab'.repeat(32))).toBe(false);
  });

  it('expires stored visitors and ignores malformed ones', () => {
    const now = 1_800_000_000_000;
    const id = 'c'.repeat(32);
    expect(parseStoredVisitor(JSON.stringify({ id, at: now - 1000 }), now)).toEqual({ id, at: now - 1000 });
    expect(parseStoredVisitor(JSON.stringify({ id, at: now - GROWTH_VISITOR_MAX_AGE_MS - 1 }), now)).toBeNull();
    expect(parseStoredVisitor(JSON.stringify({ id, at: now + 3_600_000 }), now)).toBeNull();
    expect(parseStoredVisitor('{bad', now)).toBeNull();
    expect(parseStoredVisitor(JSON.stringify({ id: 'x', at: now }), now)).toBeNull();
  });

  it('honours Do Not Track and Global Privacy Control', () => {
    expect(privacySignalsOptOut({})).toBe(false);
    expect(privacySignalsOptOut({ doNotTrack: '1' })).toBe(true);
    expect(privacySignalsOptOut({ windowDoNotTrack: '1' })).toBe(true);
    expect(privacySignalsOptOut({ msDoNotTrack: 'yes' })).toBe(true);
    expect(privacySignalsOptOut({ globalPrivacyControl: true })).toBe(true);
    expect(privacySignalsOptOut({ doNotTrack: '0', globalPrivacyControl: false })).toBe(false);
  });

  it('maps arrivals to the allowlisted sources only', () => {
    const cases: Array<[Partial<typeof base>, string]> = [
      [{}, 'direct'],
      [{ referrer: 'https://domdimabot.com/vs' }, 'direct'],
      [{ referrer: 'https://docs.domdimabot.com/en/x' }, 'docs'],
      [{ referrer: 'https://www.google.com/' }, 'search'],
      [{ referrer: 'https://duckduckgo.com/' }, 'search'],
      [{ referrer: 'https://t.co/abc' }, 'social'],
      [{ referrer: 'https://www.reddit.com/r/Twitch' }, 'social'],
      [{ referrer: 'https://www.twitch.tv/somebody' }, 'twitch'],
      [{ referrer: 'https://kick.com/somebody' }, 'kick'],
      [{ referrer: 'https://someblog.example/post' }, 'other'],
      [{ referrer: 'not a url' }, 'direct'],
      [{ hasPendingReferral: true, referrer: 'https://www.google.com/' }, 'referral'],
      [{ search: '?utm_medium=email&utm_source=x' }, 'email'],
      [{ search: '?utm_medium=cpc&utm_source=google' }, 'paid'],
      [{ search: '?utm_medium=affiliate' }, 'partner'],
      [{ search: '?utm_source=twitch' }, 'twitch'],
      [{ search: '?utm_source=x' }, 'social'],
      [{ search: '?utm_source=someone%40mail.com' }, 'other']
    ];
    for (const [input, expected] of cases) {
      const source = classifyAcquisitionSource({ ...base, ...input });
      expect(source, JSON.stringify(input)).toBe(expected);
      expect(ACQUISITION_SOURCES).toContain(source);
    }
  });

  it('puts source only on visits', () => {
    const visitor = 'd'.repeat(32);
    expect(buildAcquisitionPayload('visit', visitor, 'direct')).toEqual({ event: 'visit', visitor, source: 'direct' });
    expect(buildAcquisitionPayload('registration_started', visitor, 'direct')).toEqual({ event: 'registration_started', visitor });
  });
});

describe('growth preference helpers', () => {
  const on: GrowthPreferences = {
    version: 4, product_analytics: true, wrapped: true, personalization: true, same_product_offers: true, cross_product_offers: false
  };

  it('turns every dependent off with product statistics and keeps them off', () => {
    const off = applyGrowthChoice(on, 'product_analytics', false);
    expect(off).toEqual({ ...on, product_analytics: false, wrapped: false, personalization: false, same_product_offers: false });
    expect(applyGrowthChoice(off, 'wrapped', true)).toEqual(off);
    expect(applyGrowthChoice(applyGrowthChoice(off, 'product_analytics', true), 'wrapped', true).wrapped).toBe(true);
    expect(choicesLostWithoutAnalytics(on)).toEqual(['wrapped', 'personalization', 'same_product_offers']);
  });

  it('normalizes snapshots before sending and keeps the version', () => {
    const bad = { ...on, product_analytics: false };
    expect(normalizeGrowthPreferences(bad)).toEqual({ ...bad, wrapped: false, personalization: false, same_product_offers: false });
    expect(normalizeGrowthPreferences(bad).version).toBe(4);
  });

  it('accepts only complete plain responses', () => {
    expect(parseGrowthPreferences(on)).toEqual(on);
    expect(parseGrowthPreferences({ ...on, extra: 1 })).toEqual(on);
    expect(parseGrowthPreferences({ ...on, wrapped: 'yes' })).toBeNull();
    expect(parseGrowthPreferences({ ...on, version: -1 })).toBeNull();
    expect(parseGrowthPreferences({ error: false, data: on })).toBeNull();
    expect(parseGrowthPreferences(null)).toBeNull();
  });
});
