// Accessibility sweep: every dimasite page a person can open passes WCAG 2.2 A/AA (axe: 2.0, 2.1 and 2.2 rules) in dark and light at
// phone and desktop widths, and the first Tab on each page is a visible "Skip to main content" link that moves focus
// into the page's main region without leaving the page. OBS sources (overlays, the pet) get no skip link. The command
// dialog keeps keyboard focus inside while open and returns it to its opener.
// verify: scripts/saas-ops verify site-<run> --check ops/checks/a11y-pages-site.mjs
//
// Not covered: design mocks (/mock*, /mocks/*) are not for streamers, and OBS sources and their in-page previews
// (OBS_PREVIEWS) are stream graphics, not used by people.
// Pages are opened with empty API data, so this sees each page's layout, navigation and empty state; a feature's
// own check covers the page filled with data. A new page belongs in PAGES below.
import assert from 'node:assert/strict';
import { withBrowser, open, siteSession, layouts, reply, AxeBuilder, AXE_TAGS, CHANNEL_ID, shot } from './lib/browser-kit.mjs';

assert.equal(process.env.SAAS_TARGET || 'site', 'site', 'this check runs against the site target');

const STREAMER = 'test';
/** Pages without a login. */
const PUBLIC = [
  '/', '/es', '/login', `/commands/${STREAMER}`, `/tip/${STREAMER}`, '/download', '/observability', '/accessibility',
  '/401', '/403', '/404', '/500', '/503',
  // Bot comparison pages: the hub and every competitor, in both languages.
  ...['', '/nightbot', '/streamelements', '/fossabot', '/streamer-bot'].flatMap((page) => [`/vs${page}`, `/es/vs${page}`]),
];
/** Pages of the streamer dashboard, under /<streamer>/. */
const DASHBOARD = [
  'dashboard', 'usage', 'credits', 'commands', 'settings', 'profile', 'admin-hub', '403',
  'modules', 'modules/app', 'modules/overlays', 'modules/widgets', 'modules/widgets/duel', 'modules/widgets/dbd',
  'modules/chat-sound', 'modules/roulette', 'modules/clips', 'modules/chat-events', 'modules/triggers', 'modules/dimafx',
  'modules/ai-personality', 'modules/pet', 'modules/memories', 'modules/analytics', 'modules/analytics/timeline', 'modules/analytics/follows',
  'modules/referrals', 'modules/redemptions', 'modules/tts', 'modules/follow-defense', 'modules/moderation',
  'modules/stream-summaries', 'modules/clip-recommendations', 'modules/library',
].map((page) => `/${STREAMER}/${page}`);
const ONLY = (process.env.A11Y_ONLY || '').split(',').filter(Boolean); // while fixing: run only pages whose path contains one of these
const PAGES = [...PUBLIC.map((path) => ({ path, login: false })), ...DASHBOARD.map((path) => ({ path, login: true })),
  { path: `/oauth/authorize?request=${'r'.repeat(43)}`, login: true }, { path: '/oauth/connections', login: true }].filter(({ path }) => !ONLY.length || ONLY.some((part) => path.includes(part)));
/** Previews that draw exactly what OBS shows (Studio = OBS parity): stream graphics, not page UI, so not scanned. */
const OBS_PREVIEWS = ['app-clip-design-mock'];
/** Pages that show an error screen when their data is wrong: what must be on screen to prove the real page was scanned. */
const READY = { [`/${STREAMER}/modules/overlays`]: '.stage', [`/${STREAMER}/modules/widgets/dbd`]: 'app-widgets-page .head-chips',
  [`/${STREAMER}/dashboard`]: '[data-testid="dashboard-raids"]', '/oauth/connections': '.lf-appcard' };
/** OBS browser sources: no skip link there. */
const OBS = [`/overlays/widgets/${CHANNEL_ID}`, `/overlays/roulette/${CHANNEL_ID}`, '/pet/talk', '/mocks/dev/demo'];

const user = { id: CHANNEL_ID, login: STREAMER, display_name: 'Test' };
const at = '2026-11-20T18:00:00.000Z';
const prize = (id, label) => ({ id, label, multiplier: 1, weight: 1, action: '', copies: [`${id}c0`] });
/** Reads that a page cannot render from empty data, answered with small realistic records (shapes from each feature's own check). */
const FIXTURES = {
  [`/dashboard/${CHANNEL_ID}/bootstrap`]: { role: 'owner', channel: { id: CHANNEL_ID, name: STREAMER, chatEnabled: true }, isLive: false,
    liveStream: null, liveSession: null, totalFollowers: 120, totalSubs: 4, trend: [], streamHistory: [],
    monthlyGoals: { followersGoal: 200, followersCurrent: 120, subsGoal: 10, subsCurrent: 4 },
    kpis: { activeViewers: 0, averageViewers: 8, monthlyAverageViewers: 7, averageHoursPerStream: 3, totalBits: 500, totalStreams: 12,
      totalDonations: 0, activeFollows: 120, activeSubs: 4, monthlyGoalSubs: 10, subsProgressPct: 40 } },
  [`/dashboard/${CHANNEL_ID}/live-status`]: { isLive: false, stream: null, liveSession: null },
  [`/chat-sound/${CHANNEL_ID}`]: { revision: 1, linked: true,
    settings: { enabled: true, volume: 60, ignoreBots: true, ignoreSelf: true, ignoreCommands: false, ignoreSharedChat: true, cooldownSeconds: 1, quietMinutes: 0 },
    status: { sources: 1, ready: 1, obsPlaying: 1, tabPlaying: 0, obsSilent: 0, tabSilent: 0, outdated: 0 } },
  [`/chat-sound/${CHANNEL_ID}/overlay-token`]: { token: 'a'.repeat(43), exists: true, version: 'v1' },
  [`/pets/${CHANNEL_ID}/settings`]: { schemaVersion: 3, revision: 1, updatedAt: at,
    settings: { enabled: true, name: 'Dima', sources: { independent: true, readTts: false }, ttsAudio: 'pet',
      appearance: { kind: 'png', idleAssetId: null, talkingAssetId: null }, playback: { target: 'browser', desktopSessionId: null, vtsSessionId: null },
      tts: { enabled: true, provider: 'kokoro', language: 'en', voice: 'af_heart' },
      personality: { source: 'custom', profileId: '', prompt: 'A friendly virtual companion.' }, rules: [],
      behavior: { respondToChat: true, respondToEvents: true, cooldownSeconds: 15, maxReplyLength: 280, queueSize: 5, askLane: 'independent' } },
    profiles: [], voices: [{ provider: 'kokoro', id: 'af_heart', name: 'Heart', language: 'en', gender: 'female', featured: true }],
    runtime: { enabled: true, issues: [], playbackAvailable: true } },
  [`/pets/${CHANNEL_ID}/runtime`]: { v: 1, generation: 1, active: null, sessions: [] },
  [`/pets/${CHANNEL_ID}/overlay-token`]: { token: 'b'.repeat(43), exists: true, version: 'v1' },
  [`/speech/favorites/${CHANNEL_ID}`]: [],
  [`/moderation/${CHANNEL_ID}/settings`]: { channelID: CHANNEL_ID, channel: STREAMER, enabled: true, offenseWindowSeconds: 3600, settingsVersion: 2, rules: [] },
  [`/moderation/${CHANNEL_ID}/logs`]: { logs: [], total: 0, limit: 10, skip: 0 },
  [`/moderation/${CHANNEL_ID}/decisions`]: { decisions: [], total: 0, limit: 10, skip: 0 },
  '/referrals/stats': { planType: 'PREMIUM', codeLimit: 5, codesUsed: 1, codesRemaining: 4, totalSignups: 2, totalConversions: 1, totalEarned: 500,
    currentBalance: 500, channelID: CHANNEL_ID, role: 'owner',
    codes: [{ _id: 'c1', code: 'TESTFRIENDS', owner: CHANNEL_ID, label: 'Friends', stats: { signups: 2, conversions: 1 }, active: true, createdAt: at, updatedAt: at }] },
  [`/roulettes/${CHANNEL_ID}`]: { revision: 1, serverTime: Date.parse(at), activeId: 'r1', visible: false, draw: null, history: [], hideAt: null, actionRuns: [],
    roulettes: [{ id: 'r1', name: 'Friday prizes', alias: 'friday', design: 'reel', cardSize: 'large', durationSeconds: 1,
      colors: ['#cbbaff', '#f4c968', '#ec9baf', '#a5d5c2'],
      settings: { insertion: 'append', duplicate: 'separate', shuffleBeforeDraw: false, showOnStart: true, hideAfterSeconds: null, winnerAction: 'keep' },
      items: [prize('i1', 'Song request'), prize('i2', 'Hydrate')], order: ['i1c0', 'i2c0'] }] },
  [`/roulettes/${CHANNEL_ID}/overlay-token`]: { token: null, exists: false, version: null },
  [`/dashboard/${CHANNEL_ID}/raids`]: { tracking: { incoming: true, outgoing: true }, updatedAt: at, pending: false, stale: false,
    summary: { days: 7, from: at, to: at, totals: [{ _id: 'incoming', raids: 1, viewers: 12, biggest: 12, followsAfter: 2, evaluatedRaids: 1 }],
      incoming: [{ peerID: '42', peerName: 'Friendly Raider', peerLogin: 'friendly_raider', viewers: 12, occurredAt: at, followsAfter: 2, lastOutgoingAt: null }],
      outgoing: [], topIncoming: [{ _id: '42', name: 'Friendly Raider', login: 'friendly_raider', count: 1, viewers: 12, lastAt: at, lastOutgoingAt: null }], topOutgoing: [] } },
  [`/widgets/${CHANNEL_ID}/duel`]: { revision: 1, serverTime: Date.parse(at), connected: true, challenge: null, run: null,
    settings: { enabled: true, timeoutEnabled: true, timeoutSeconds: 60, language: 'en', leaderboard: true, rivalries: true,
      rules: { hp: 100, damage: 100, extraTurnChance: 15, heavyChance: 24, specialChance: 8, critChance: 10, defenseChance: 15, healChance: 20,
        healCharges: 5, healMin: 25, healMax: 40, comboHealChance: 35, streamerBoost: 200, streamerUltimate: 40, ultimate: 2 } } },
  [`/widgets/${CHANNEL_ID}/duel/leaderboard`]: { players: [{ login: 'sharpshooter', kills: 6, deaths: 2, kd: 3 }], ranked: 1, duels: 9, status: 'live' },
  [`/memories/${CHANNEL_ID}`]: { items: [], total: 0 },
  [`/goals/${CHANNEL_ID}`]: { plan: 'premium', limit: 5, metrics: ['followers', 'subscriptions', 'bits'], revision: 1, goals: [], canManage: true },
  [`/analytics/follows/${CHANNEL_ID}`]: { role: 'owner', channelID: CHANNEL_ID, channelName: 'Test',
    filters: { status: 'active', mutual: 'all', order: 'desc', search: '' },
    rows: [{ follower_id: '42', follower_login: 'friendly_raider', follower_name: 'Friendly Raider', mutual: true, status: 'active', followed_at: at, ended_at: null }],
    pagination: { page: 1, limit: 20, total: 1, totalPages: 1 }, summary: { activeCount: 1, mutualCount: 1, nonMutualCount: 0 } },
  [`/follow-defense/${CHANNEL_ID}/settings`]: { channelID: CHANNEL_ID, channel: STREAMER, enabled: true, silentModeEnabled: true, protectionModeEnabled: true,
    attackModeEnabled: true, resetAttackOnNewRaid: true, silentThresholdX: 10, silentWindowYSeconds: 5, protectionThresholdB: 100, attackThreshold: null,
    silentDurationSeconds: 60, baselineFollowsPerHour: null, language: 'en', settingsVersion: 1 },
  [`/follow-defense/${CHANNEL_ID}/status`]: { mode: 'normal', channelID: CHANNEL_ID, channelLogin: STREAMER, channelName: 'Test', modeStartedAt: Date.parse(at),
    burstStartedAt: 0, expiresAt: 0, triggeredBy: 'threshold', lastTransitionReason: '', lastUpdatedAt: Date.parse(at), trackedCount: 0, dynamicBaseline: null, raid: null },
  [`/follow-defense/${CHANNEL_ID}/attacks`]: { entries: [], logs: [], total: 0, page: 1, limit: 10 },
  [`/follow-defense/${CHANNEL_ID}/hate-raids`]: { sources: [], total: 0, page: 1, limit: 10 },
  [`/follow-defense/${CHANNEL_ID}/raid-sessions`]: { sessions: [], total: 0, page: 1, limit: 20, canBan: true, planTier: 'premium', canBanSession: true, canBanIndividual: false },
};
const sequence = { character: true, fixedCharacterId: null, poll: true, perks: true, perkCount: 4 };
FIXTURES[`/widgets/${CHANNEL_ID}`] = { wins: { killer: 2, survivor: 1 }, revision: 1, serverTime: Date.parse(at), packId: 'dbd-killer-challenge', visible: true,
  loadouts: { killer: { characterId: null, perkIds: [] }, survivor: { characterId: null, perkIds: [] } }, phase: 'idle', run: null, nextAt: null,
  config: { language: 'en', characterDesign: 'cards', spinSeconds: 1, pollSeconds: 15, channelPointsVoting: false, channelPointsPerVote: 100,
    includeUnavailable: false, excludedIds: [], perkTuning: {}, subWheels: [], sequences: { killer: sequence, survivor: sequence }, targets: { killer: 3, survivor: 4 } } };
FIXTURES[`/widgets/${CHANNEL_ID}/catalog`] = { researchedAt: at,
  packs: ['killer', 'survivor'].flatMap((role) => ['challenge', 'characters', 'perks'].map((mode) => ({ id: `dbd-${role}-${mode}`, game: 'Dead by Daylight', role, mode }))),
  entries: [{ id: 'k1', english: 'The Trapper', spanish: 'El Trampero', image_url: '', role: 'killer', kind: 'character', available: true },
    { id: 'p1', english: 'Brutal Strength', spanish: 'Fuerza bruta', image_url: '', role: 'killer', kind: 'perk', available: true }] };
FIXTURES[`/widgets/${CHANNEL_ID}/events`] = { revision: 1, settings: { enabled: false, active: false, activeSince: null, allowTestEvents: true, rules: [] } };
// Overlay Studio with one alert design (shape from ops/checks/alert-studio-event-text-browser.mjs), and an empty triggers list.
const textLayer = (text) => ({ id: 'line', kind: 'text', text, fontSize: 48, x: 0, y: 0, width: 800, height: 240, visible: true, locked: false });
FIXTURES[`/overlay-studio/${CHANNEL_ID}`] = { schemaVersion: 1, revision: 1,
  designs: [{ id: 'design', name: 'Alerts', revision: 1, width: 800, height: 240, events: {
    follow: { duration: 2, widgets: [textLayer('$(user) followed')] }, bits: { duration: 2, widgets: [textLayer('$(user) sent $(cheer.amount) bits')] } } }],
  scenes: [{ id: 'main', name: 'Main', publicId: 'd'.repeat(48), revision: 1, width: 1280, height: 720, waitFor: ['bits'],
    widgets: [{ id: 'alert', kind: 'alert', designId: 'design', events: ['follow', 'bits'], x: 0, y: 0, width: 800, height: 240, visible: true, locked: false }] }] };
FIXTURES[`/overlay-studio/${CHANNEL_ID}/connections`] = { checkedAt: Date.parse(at), pollingFailed: false, scenes: [] };
FIXTURES[`/overlay-studio/${CHANNEL_ID}/queue`] = { state: { revision: 0, all: false, platforms: {} }, connected: 0, events: [] };
FIXTURES[`/triggers/${CHANNEL_ID}`] = [];
/** `/oauth/*` reads (raw JSON): a desktop app asking for access, and one connected app. */
const OAUTH = {
  [`/oauth/requests/${'r'.repeat(43)}`]: { client_id: 'dima-desktop', client_name: 'Dima Desktop', device_name: 'Streaming PC', scopes: ['desktop:connect', 'channel:read', 'pet:receive'],
    redirect_uri: 'http://127.0.0.1:53682/callback', client_kind: 'first_party', recognized: true, callback_host: '127.0.0.1', resource: 'https://api.domdimabot.com/v1', channel_selection: false },
  '/oauth/browser-session': { user_id: CHANNEL_ID, channel_id: CHANNEL_ID, name: 'Test', channels: [{ id: CHANNEL_ID, name: 'Test', role: 'owner' }] },
  '/oauth/connections': { sessions: [{ _id: 's1', grant_id: 'g1', client_id: 'dima-desktop', client_name: 'Dima Desktop', channel_id: CHANNEL_ID, resource: 'https://api.domdimabot.com/v1',
    device_name: 'Streaming PC', scopes: ['desktop:connect', 'channel:read'], last_used_at: at, expires_at: '2027-01-20T18:00:00.000Z', createdAt: at }] },
};
// Logged in as the owner with every permission; reads not in FIXTURES get empty data from the kit, and no write is answered.
const api = ({ method, path, query, body }) => {
  if (method === 'GET' && Object.hasOwn(FIXTURES, path)) return structuredClone(FIXTURES[path]);
  // Studio's text preview only fills variables into sample text: a read, though it is a POST.
  if (method === 'POST' && path === `/overlay-studio/${CHANNEL_ID}/preview`) return (body?.texts ?? []).map((text) => text.replaceAll('$(user)', body.user ?? 'viewer'));
  // OAuth answers are not wrapped in the usual { error, data } envelope.
  if (method === 'GET' && Object.hasOwn(OAUTH, path)) return reply(200, structuredClone(OAUTH[path]));
  if (method === 'GET' && path === '/referrals/ledger') return { view: query.get('view') || 'people', items: [], page: 1, hasMore: false };
  if (path === '/users') return { id: CHANNEL_ID, username: STREAMER, display_name: 'Test' };
  if (path === '/auth/session') return { twitch: user, app: siteSession()['dimasite.session.v1'].appUser };
  if (path.startsWith('/auth/access/')) {
    const asked = (query.get('permissions') || '').split(',').filter(Boolean);
    return { allowed: true, permissions: Object.fromEntries(asked.map((permission) => [permission, true])) };
  }
  if (path.endsWith('/access')) return { allowed: true, role: 'owner', planTier: 'premium' };
  return undefined;
};

/** Waits for the page to render: its main region, then a moment for late content (the assistant loads on idle). */
async function settle(page) {
  await page.waitForLoadState('load');
  await page.locator('main, [role="main"]').first().waitFor({ state: 'attached', timeout: 15_000 }).catch(() => {});
  await page.waitForLoadState('networkidle', { timeout: 4_000 }).catch(() => {});
  await page.waitForTimeout(300);
}

const failures = [];

async function sweepLayout(browser, layout) {
  const views = {};
  // One tab open at a time per layout (PAGES lists the logged-out pages first), to keep memory down.
  const viewFor = async (login) => {
    if (!views[login]) {
      for (const key of Object.keys(views)) { closeClean(views[key], layout); await views[key].close(); delete views[key]; }
      views[login] = await open(browser, { ...layout, api, ...(login ? { storage: siteSession() } : {}) });
    }
    return views[login];
  };
  for (const { path, login } of PAGES) {
    try {
      await checkPage(await viewFor(login), layout, path);
    } catch (error) {
      failures.push(`${layout.label} ${path.split('?')[0]}: the check could not finish the page: ${String(error.message).split('\n')[0]}`);
      if (!browser.isConnected()) throw error;
      for (const key of Object.keys(views)) { await views[key].close().catch(() => {}); delete views[key]; }
    }
  }
  for (const view of Object.values(views)) { closeClean(view, layout); await view.close(); }
}

/** Nothing left the machine through a redirect and no write went out unanswered (the kit's assertClean, as a failure line). */
function closeClean(view, layout) {
  try { view.assertClean({ label: layout.label }); } catch (error) { failures.push(`${layout.label}: ${String(error.message).split('\n')[0]}: ${[...view.escaped, ...view.unmocked.filter((call) => !call.startsWith('GET '))].join(', ')}`); }
}

async function checkPage(view, layout, path) {
  {
    const { page } = view;
    const label = `${layout.label} ${path.split('?')[0]}`;
    const errorsBefore = view.errors.length;
    const consoleBefore = view.consoleErrors.length;
    await view.goto(path);
    await settle(page);
    // Prerendered pages are folders (es/index.html): the verify server adds a trailing slash, nginx does not.
    const landed = new URL(page.url()).pathname.replace(/(.)\/$/, '$1');
    const ready = READY[path.split('?')[0]];
    if (ready && !(await page.locator(ready).first().isVisible())) failures.push(`${label}: ${ready} is not on screen, so the loaded page was not scanned (check its FIXTURES)`);
    // A redirect means another page was scanned in this one's place.
    if (landed !== path.split('?')[0]) failures.push(`${label}: redirected to ${landed}, so the page itself was not scanned`);
    if (view.errors.length > errorsBefore) failures.push(`${label}: page errors: ${view.errors.slice(errorsBefore).join(' | ').slice(0, 300)}`);
    // One main region per page, never nested: the skip link's target and the screen-reader "main" landmark.
    const mains = await page.evaluate(() => [...document.querySelectorAll('main, [role="main"]')]
      .filter((element) => element.getClientRects().length).map((element) => element.parentElement?.closest('main, [role="main"]') ? 'nested' : 'top'));
    if (mains.length !== 1 || mains[0] !== 'top') failures.push(`${label}: expected one top-level main region, found ${mains.length ? mains.join(', ') : 'none'}`);
    // A template that throws leaves its text blank, which axe would then report as missing labels.
    const crash = view.consoleErrors.slice(consoleBefore).find((text) => /^ERROR \w*Error/.test(text));
    if (crash) failures.push(`${label}: the page threw while rendering (give it a fixture in FIXTURES): ${crash.split('\n')[0].slice(0, 160)} in ${crash.match(/at (\w+Component\w*)/)?.[1] ?? 'an unknown component'}`);

    let builder = new AxeBuilder({ page }).withTags(AXE_TAGS);
    for (const selector of OBS_PREVIEWS) builder = builder.exclude(selector);
    const { violations } = await builder.analyze();
    for (const violation of violations) {
      failures.push(`${label}: ${violation.id} (${violation.impact}) ${violation.help} → ${violation.nodes.slice(0, 4).map((node) => node.target.join(' ')).join(', ')}${violation.nodes.length > 4 ? ` (+${violation.nodes.length - 4})` : ''}`);
    }
    if (violations.length) await shot(page, `a11y ${label}`, { fullPage: true });

    // Keyboard: the skip link once per page, in the desktop layouts (phones have no Tab key).
    if (layout.width >= 1024) {
      // Start the keyboard from the top of the document, as a fresh page load does.
      await page.evaluate(() => {
        window.scrollTo(0, 0);
        document.body.setAttribute('tabindex', '-1');
        document.body.focus();
        document.body.removeAttribute('tabindex');
      });
      await page.keyboard.press('Tab');
      await page.waitForTimeout(100);
      const skip = await page.evaluate(() => {
        const link = document.activeElement;
        const box = link?.getBoundingClientRect();
        // On screen and on top: the element drawn at its centre is the link itself (nothing covers it).
        const top = box ? document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2) : null;
        return { isSkip: !!link?.classList.contains('skip-link'), text: link?.textContent?.trim(),
          visible: !!box && box.top >= 0 && box.bottom <= innerHeight && box.width > 0 && !!top && (top === link || link.contains(top)) };
      });
      if (!skip.isSkip) failures.push(`${label}: the first Tab does not reach the skip link`);
      else {
        if (!skip.visible) failures.push(`${label}: the focused skip link is not on screen`);
        // /es and /es/... are Spanish pages: their skip link is Spanish whatever the stored language.
        if (skip.text !== (path === '/es' || path.startsWith('/es/') ? 'Saltar al contenido principal' : 'Skip to main content')) failures.push(`${label}: skip link text is "${skip.text}"`);
        const before = page.url();
        await page.keyboard.press('Enter');
        await page.waitForTimeout(150);
        const after = await page.evaluate(() => {
          const main = document.querySelector('main, [role="main"]');
          return { inMain: !!main && main.contains(document.activeElement) };
        });
        if (page.url() !== before) failures.push(`${label}: the skip link navigated to ${page.url()}`);
        if (!after.inMain) failures.push(`${label}: after the skip link, focus is not in the main region`);
        // The next Tab reaches the first control of the page content.
        await page.keyboard.press('Tab');
        const next = await page.evaluate(() => {
          const main = document.querySelector('main, [role="main"]');
          const active = document.activeElement;
          const box = active?.getBoundingClientRect();
          const x = box ? Math.min(Math.max(box.left + box.width / 2, 0), innerWidth - 1) : 0;
          const y = box ? Math.min(Math.max(box.top + Math.min(box.height / 2, 10), 0), innerHeight - 1) : 0;
          const atPoint = box ? document.elementFromPoint(x, y) : null;
          return { inMain: !!active && active !== main && !!main?.contains(active), what: active?.outerHTML.slice(0, 80) ?? 'nothing',
            // WCAG 2.4.11: not hidden under the sticky header (or anything else).
            covered: !!box && box.width > 0 && !!atPoint && atPoint !== active && !active.contains(atPoint) && !atPoint.contains(active) };
        });
        if (!next.inMain) failures.push(`${label}: the Tab after skipping does not land in the page content (focus on ${next.what})`);
        else if (next.covered) failures.push(`${label}: after skipping, the focused control is covered (WCAG 2.4.11): ${next.what}`);
      }
    }
    if (process.env.A11Y_PROGRESS) console.log(`done ${label}`);
  }
}

await withBrowser(async (browser) => {
  // Layouts run side by side in one browser (A11Y_TABS at a time, default 4) to stay inside verify's time limit.
  const queue = layouts({ widths: [390, 1280] });
  const tabs = Number(process.env.A11Y_TABS || 4);
  await Promise.all(Array.from({ length: tabs }, async () => {
    for (let layout = queue.shift(); layout; layout = queue.shift()) await sweepLayout(browser, layout);
  }));

  // Spanish label.
  {
    const view = await open(browser, { width: 1280, height: 900, lang: 'es', path: '/login' });
    await settle(view.page);
    await view.page.keyboard.press('Tab');
    const text = await view.page.evaluate(() => document.activeElement?.textContent?.trim());
    if (text !== 'Saltar al contenido principal') failures.push(`es /login: skip link text is "${text}"`);
    await view.close();
  }

  // Accessibility statement: reached from the landing footer, in Spanish, with a language button whose name holds its visible text (2.5.3).
  if (!ONLY.length || ONLY.some((part) => '/accessibility'.includes(part))) {
    const view = await open(browser, { width: 390, height: 844, lang: 'es', path: '/' });
    const { page } = view;
    // Click once the landing itself is in Spanish; before that the link is a plain page load that starts in English.
    const link = page.locator('footer a[href="/accessibility"]').filter({ hasText: 'Accesibilidad' });
    await link.waitFor({ timeout: 15_000 });
    await link.click();
    await page.waitForURL('**/accessibility');
    const heading = await page.locator('main h1').textContent({ timeout: 10_000 }).catch(() => '');
    if (heading?.trim() !== 'Accesibilidad') failures.push(`es /accessibility: heading is "${heading?.trim()}"`);
    const mail = await page.locator('main a[href^="mailto:"]').getAttribute('href');
    if (mail !== 'mailto:support@domdimabot.com?subject=Accesibilidad') failures.push(`es /accessibility: email link is "${mail}"`);
    const language = page.locator('header button').first();
    const [visible, name] = [(await language.textContent())?.trim(), await language.getAttribute('aria-label')];
    if (!visible || !name?.startsWith(visible)) failures.push(`es /accessibility: language button "${visible}" is named "${name}"`);
    if (await page.evaluate(() => /\{\{|accessibility\./.test(document.querySelector('main')?.textContent ?? ''))) failures.push('es /accessibility: untranslated text');
    view.assertClean({ label: 'accessibility statement' });
    await view.close();
  }

  // Dialogs (WCAG 2.4.3): opening one with the keyboard moves focus into it, Tab stays inside, Esc gives focus back.
  if (!ONLY.length || ONLY.some((part) => '/test/commands'.includes(part))) {
    const view = await open(browser, { width: 1280, height: 900, api, storage: siteSession(), path: `/${STREAMER}/commands` });
    const { page } = view;
    const opener = page.getByRole('button', { name: 'New command', exact: true }).first();
    await opener.waitFor({ timeout: 15_000 });
    await opener.focus();
    await page.keyboard.press('Enter');
    const dialog = page.locator('[role="dialog"][aria-modal="true"]').first();
    await dialog.waitFor();
    await page.waitForTimeout(200);
    const inside = () => dialog.evaluate((element) => element.contains(document.activeElement));
    if (!(await inside())) failures.push('/test/commands: opening the command dialog does not move focus into it');
    for (let step = 0; step < 30; step += 1) {
      await page.keyboard.press(step % 5 === 4 ? 'Shift+Tab' : 'Tab');
      if (!(await inside())) {
        failures.push(`/test/commands: Tab ${step + 1} leaves the open command dialog for ${await page.evaluate(() => document.activeElement?.outerHTML.slice(0, 80))}`);
        break;
      }
    }
    await page.keyboard.press('Escape');
    await dialog.waitFor({ state: 'detached', timeout: 5_000 }).catch(() => failures.push('/test/commands: Esc does not close the command dialog'));
    if (!(await opener.evaluate((element) => element === document.activeElement))) failures.push('/test/commands: closing the command dialog does not return focus to "New command"');
    view.assertClean({ label: 'command dialog' });
    await view.close();
  }

  // OBS sources: no skip link.
  {
    const view = await open(browser, { width: 1280, height: 900, api });
    for (const path of OBS) {
      await view.goto(path);
      await view.page.waitForLoadState('load');
      await view.page.waitForTimeout(800);
      if (await view.page.locator('.skip-link').count()) failures.push(`${path}: an OBS source shows a skip link`);
    }
    await view.close();
  }
});

console.log(`${PAGES.length} pages × 4 layouts scanned, ${failures.length} problem(s)`);
assert.deepEqual(failures, [], `accessibility problems:\n${failures.join('\n')}`);
console.log('ok: every page passes WCAG 2.2 A/AA (axe) and has a working skip link');
