/**
 * The DomDimaBot logo banner check (dimabot/LOGO_BANNER_DISCOUNT.md part 4). Every 15 s, for the channels with OBS
 * sources here plus the ones verified now, a channel passes when some page of protocol 3 or later (BRAND_BANNER_PROTOCOL)
 * shows a published overlay whose banner follows the scene rules (brandBannerSceneCheck), the page's latest
 * `bannerState` (sent with `overlay-health`) says OBS draws it whole at the overlay's size, and the Twitch stream is
 * live. While it passes, Valkey `twitch:<channel>:brand-banner:verified` holds `{ since, sceneId, design }` (TTL 45 s,
 * rewritten every tick); the first failed tick deletes it. Billing reads only that key, so every doubt fails closed.
 * The overlay link (publicId) is a secret: it never goes into the key, the sessions or the Studio answer.
 *
 * One api-server process owns the sockets (no Socket.IO adapter), so the verified set lives in memory. On startup every
 * session still open is closed and its key deleted: the new process proves the banner again before any discount.
 */
import { Schema, Types, model } from 'mongoose';
import { getDragonflyClient } from '../../utils/databases/dragonfly.database.js';
import { getMongoDBConnection } from '../../utils/databases/mongodb.database.js';
import { getLiveChannelsByChannelIdMap } from '../../utils/siteanalytics.js';
import { brandBannerHeight, brandBannerMinWidth, brandBannerSceneCheck, type BrandBannerSceneIssue } from '../widget-contract.js';
import { BRAND_BANNER_PROTOCOL } from '../protocol.js';
import type { OverlayScene, OverlayWidget } from '../model.js';

export const BANNER_TICK_MS = 15_000;
export const BANNER_KEY_TTL_S = 45;
/** A page report older than this no longer counts (three missed 15 s reports). */
export const BANNER_REPORT_MAX_AGE_MS = 45_000;
export const bannerKey = (channel: string) => `twitch:${channel}:brand-banner:verified`;

/** Styles the page found hiding the banner frame or one of its ancestors (`transform`: the canvas is not at its scale). */
export const BANNER_HIDING = ['display', 'visibility', 'opacity', 'filter', 'mask', 'clip-path', 'blend', 'transform'] as const;
/** What a protocol 3 OBS page reports about its banner (`bannerState` in `overlay-health`), as the API keeps it. */
export interface BannerReport {
  at: number; revision: number; layerId: string | null;
  /** `window.obsstudio` exists: the page runs in an OBS browser source. */
  obs: boolean;
  /** Last obsSourceActiveChanged / obsSourceVisibleChanged; null until the first event. */
  active: boolean | null; shown: boolean | null;
  /** document.visibilityState === 'visible'. */
  visible: boolean;
  viewport: { width: number; height: number };
  /** The banner frame's getBoundingClientRect(), or null when the page draws none. */
  box: { x: number; y: number; width: number; height: number } | null;
  loaded: boolean;
  hiddenBy: typeof BANNER_HIDING[number] | null;
}
const finite = (value: unknown, min: number, max: number): number | undefined => typeof value === 'number' && Number.isFinite(value) && value >= min && value <= max ? value : undefined;
const flag = (value: unknown): boolean | null | undefined => value === null || typeof value === 'boolean' ? value : undefined;
/** The page's `bannerState`, checked field by field; anything malformed is no report at all. */
export function parseBannerState(raw: unknown, revision: number, at: number): BannerReport | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const r = raw as Record<string, unknown>, viewport = r.viewport as Record<string, unknown> | null, box = r.box as Record<string, unknown> | null;
  const layerId = r.layerId === null ? null : typeof r.layerId === 'string' && /^[a-zA-Z0-9_-]{1,100}$/.test(r.layerId) ? r.layerId : undefined;
  const active = flag(r.active), shown = flag(r.shown);
  const width = finite(viewport?.width, 0, 100_000), height = finite(viewport?.height, 0, 100_000);
  if (layerId === undefined || active === undefined || shown === undefined || typeof r.obs !== 'boolean' || typeof r.visible !== 'boolean' || typeof r.loaded !== 'boolean'
    || width === undefined || height === undefined || !(r.hiddenBy === null || BANNER_HIDING.includes(r.hiddenBy as never))) return undefined;
  let frame: BannerReport['box'] = null;
  if (box !== null) {
    if (!box || typeof box !== 'object') return undefined;
    const x = finite(box.x, -1e6, 1e6), y = finite(box.y, -1e6, 1e6), w = finite(box.width, 0, 1e6), h = finite(box.height, 0, 1e6);
    if (x === undefined || y === undefined || w === undefined || h === undefined) return undefined;
    frame = { x, y, width: w, height: h };
  }
  return { at, revision, layerId, obs: r.obs, active, shown, visible: r.visible, viewport: { width, height }, box: frame, loaded: r.loaded, hiddenBy: r.hiddenBy as BannerReport['hiddenBy'] };
}

/**
 * Why a channel gets no discount, from the furthest from passing to the closest (Studio ranking uses this order).
 * Scene rules (brandBannerSceneCheck) come first, then the page, then the stream.
 */
export const BANNER_REASONS = ['not-published', 'no-banner', 'several-banners', 'scene-too-small', 'not-top', 'hidden', 'too-small', 'aspect', 'off-canvas',
  'no-source', 'old-source', 'no-report', 'not-obs', 'source-hidden', 'updating', 'source-size', 'banner-hidden', 'stream-offline'] as const;
export type BannerReason = typeof BANNER_REASONS[number];
const closeness = (reason: BannerReason) => BANNER_REASONS.indexOf(reason);
/** One OBS page as the check sees it: its published overlay (as last loaded by the API), version and latest report. */
export interface BannerPeer { key: string; sceneId: string; connected: boolean; protocol: number; revision: number; snapshot: { width: number; height: number; widgets: readonly OverlayWidget[] }; report?: BannerReport }
export type PeerResult = { ok: true; sceneId: string; design: string } | { ok: false; reason: BannerReason; sceneId: string; obs: boolean };

/** Everything but the stream for one page, in BANNER_REASONS order. */
export function checkBannerPeer(peer: BannerPeer, now: number): PeerResult {
  // A page that left (kept for a while so it can reconnect) no longer counts as an OBS source.
  const fail = (reason: BannerReason): PeerResult => ({ ok: false, reason, sceneId: peer.sceneId, obs: peer.connected && !!peer.report?.obs });
  const scene = peer.snapshot, checked = brandBannerSceneCheck(scene);
  if (checked.issue !== null) return fail(checked.issue as BrandBannerSceneIssue);
  const { banner, spec } = checked;
  if (!peer.connected) return fail('no-source');
  if (peer.protocol < BRAND_BANNER_PROTOCOL) return fail('old-source');
  const report = peer.report;
  if (!report || now - report.at > BANNER_REPORT_MAX_AGE_MS || report.at > now + 5_000) return fail('no-report');
  if (!report.obs) return fail('not-obs');
  if (report.active === false || report.shown === false || !report.visible) return fail('source-hidden');
  if (report.revision !== peer.revision || report.layerId !== banner.id) return fail('updating');
  // The OBS source must be the overlay's size (aspect and at least 98% of its width): a smaller source draws a smaller banner.
  const { width: vw, height: vh } = report.viewport;
  if (!(vw > 0 && vh > 0) || Math.abs(vw / vh - scene.width / scene.height) > 0.01 * (scene.width / scene.height) || vw < 0.98 * scene.width) return fail('source-size');
  const scale = Math.min(vw / scene.width, vh / scene.height), box = report.box;
  if (report.hiddenBy !== null) return fail('banner-hidden');
  // The new design's frame is not there yet or still loading (a design change in a publish replaces the frame).
  if (!report.loaded) return fail('updating');
  if (!box) return fail('banner-hidden');
  // Whole inside the page (1 px of rounding), and at least the minimum size at the page's scale.
  const minWidth = brandBannerMinWidth(spec, scene.width);
  if (box.x < -1 || box.y < -1 || box.x + box.width > vw + 1 || box.y + box.height > vh + 1
    || box.width < minWidth * scale - 1 || box.height < brandBannerHeight(spec, minWidth) * scale - 1) return fail('banner-hidden');
  return { ok: true, sceneId: peer.sceneId, design: spec.id };
}

/** The Studio's ranking: pages showing the requested overlay first, OBS over plain browser tabs, then the closest to passing. */
export function rankBannerResults(results: readonly PeerResult[], sceneId?: string): PeerResult | undefined {
  const score = (result: PeerResult) => [result.sceneId === sceneId ? 1 : 0, result.ok || result.obs ? 1 : 0, result.ok ? BANNER_REASONS.length : closeness(result.reason)];
  return [...results].sort((a, b) => { const x = score(a), y = score(b); return y[0] - x[0] || y[1] - x[1] || y[2] - x[2]; })[0];
}

/** What stops an overlay before any page matters: its saved copy, then its published one ("not-published": publishing fixes it). */
function copiesReason(scene: OverlayScene): BannerReason | null {
  const draft = brandBannerSceneCheck(scene).issue, published = scene.published ? brandBannerSceneCheck(scene.published).issue : 'no-banner';
  if (draft === 'no-banner') return draft;
  return published === null ? null : draft ?? 'not-published';
}

/** `savedAt`: the last time the key was written. */
interface Verified { since: number; sceneId: string; design: string; savedAt: number; session?: Types.ObjectId }
/** What the verifier writes: Valkey for billing, Mongo sessions for the owner's spot checks. Tests pass fakes. */
export interface BannerStore {
  set(channel: string, value: { since: number; sceneId: string; design: string }): Promise<void>;
  del(channel: string): Promise<void>;
  /** Channels whose Twitch stream is live now (fresh data only); throws when unknown. */
  live(): Promise<ReadonlySet<string>>;
  startSession(channel: string, sceneId: string, design: string, at: Date): Promise<Types.ObjectId | undefined>;
  endSession(id: Types.ObjectId, at: Date, reason: string): Promise<void>;
  /** Closes every open session (a restart) and returns their channels. */
  closeOpenSessions(at: Date, reason: string): Promise<string[]>;
}
export interface StudioBannerStatus {
  verified: boolean; since: number | null; sceneId: string | null; design: string | null;
  /** The first thing to fix (null: verified, or passing and verified at the next check). */
  reason: BannerReason | null; live: boolean; checkedAt: number; nextCheckMs: number;
}

export function createBrandBannerVerifier(store: BannerStore, now: () => number = Date.now) {
  const verified = new Map<string, Verified>();
  /** Channels whose key still needs deleting (a failed DEL is retried next tick; the TTL ends it anyway). */
  const stale = new Set<string>();
  /** Grace used after a publish, per page and published revision: one tick only. */
  const graced = new Map<string, string>();
  let restored: Promise<void> | undefined, busy = false, lastTick = 0;
  /** Once per process, before the first check: sessions left open by the last one end and their keys go now. */
  const restore = () => restored ??= (async () => {
    for (const channel of await store.closeOpenSessions(new Date(now()), 'restart')) {
      if (verified.has(channel)) continue;
      try { await store.del(channel); } catch { stale.add(channel); }
    }
  })().catch(error => { restored = undefined; throw error; });

  async function end(channel: string, reason: string): Promise<void> {
    const current = verified.get(channel); verified.delete(channel); stale.add(channel);
    if (current?.session) await store.endSession(current.session, new Date(now()), reason).catch(() => {});
  }
  /** One pass: `byChannel` holds every OBS page this server knows, by channel. */
  async function tick(byChannel: ReadonlyMap<string, readonly BannerPeer[]>): Promise<void> {
    if (busy) return; busy = true;
    try {
      await restore();
      const at = now();
      let live: ReadonlySet<string> = new Set();
      try { live = await store.live(); } catch { /* unknown = not live: fail closed */ }
      for (const channel of new Set([...byChannel.keys(), ...verified.keys(), ...stale])) {
        const results = (byChannel.get(channel) ?? []).map(peer => ({ peer, result: checkBannerPeer(peer, at) }));
        let pass = results.find(item => item.result.ok)?.result as Extract<PeerResult, { ok: true }> | undefined;
        const current = verified.get(channel);
        if (!pass && current && live.has(channel)) {
          // Just published: the page has one tick to load the new revision (the new copy already passes the scene rules,
          // and OBS still shows the source), or to load a new design's frame. Any other page on the current revision gets none.
          const waiting = results.find(item => !item.result.ok && item.result.reason === 'updating' && item.peer.sceneId === current.sceneId
            && (item.peer.report!.revision < item.peer.revision || item.peer.report!.layerId !== null && !item.peer.report!.loaded));
          if (waiting && graced.get(waiting.peer.key) !== String(waiting.peer.revision)) {
            graced.set(waiting.peer.key, String(waiting.peer.revision));
            pass = { ok: true, sceneId: current.sceneId, design: current.design };
          }
        }
        if (!pass || !live.has(channel)) {
          if (current) await end(channel, !pass ? (rankBannerResults(results.map(item => item.result), current.sceneId) as { reason?: string } | undefined)?.reason ?? 'no-source' : 'stream-offline');
          if (stale.has(channel)) { try { await store.del(channel); stale.delete(channel); } catch { /* retried next tick; the key expires anyway */ } }
          continue;
        }
        let entry = current;
        if (entry && (entry.sceneId !== pass.sceneId || entry.design !== pass.design)) { await end(channel, 'changed'); entry = undefined; }
        entry ??= { since: at, sceneId: pass.sceneId, design: pass.design, savedAt: at };
        // Verified means billing can see the key: a failed write starts nothing, and ends what outlived the last good one.
        try { await store.set(channel, { since: entry.since, sceneId: entry.sceneId, design: entry.design }); entry.savedAt = at; }
        catch {
          if (current && at - entry.savedAt >= BANNER_KEY_TTL_S * 1000) await end(channel, 'not-saved');
          else if (!verified.has(channel)) stale.add(channel);
          continue;
        }
        verified.set(channel, entry); stale.delete(channel);
        // After the key, so a slow Mongo never delays it; a failed write is tried again next tick.
        entry.session ??= await store.startSession(channel, entry.sceneId, entry.design, new Date(entry.since)).catch(() => undefined);
      }
      for (const [key, revision] of graced) if (![...byChannel.values()].some(list => list.some(peer => peer.key === key && String(peer.revision) === revision))) graced.delete(key);
      lastTick = at;
    } finally { busy = false; }
  }
  /** On demand for the Studio: the channel's status and the first thing to fix, ranking its pages. */
  async function status(channel: string, scenes: readonly OverlayScene[], peers: readonly BannerPeer[], sceneId?: string): Promise<StudioBannerStatus> {
    const at = now(), current = verified.get(channel);
    let live = false;
    try { live = (await store.live()).has(channel); } catch { /* unknown = not live */ }
    const base = { verified: !!current, since: current?.since ?? null, sceneId: current?.sceneId ?? null, design: current?.design ?? null, live, checkedAt: at,
      nextCheckMs: Math.max(0, BANNER_TICK_MS - (at - lastTick)) };
    if (current) return { ...base, reason: null };
    // The overlay being edited: what its saved and published copies say comes before any page (OBS plays the published one).
    const scene = scenes.find(s => s.id === sceneId), copies = scene && copiesReason(scene);
    if (copies) return { ...base, reason: copies };
    const results: PeerResult[] = peers.map(peer => checkBannerPeer(peer, at));
    if (scene && !results.some(result => result.sceneId === scene.id)) results.push({ ok: false, reason: 'no-source', sceneId: scene.id, obs: false });
    const best = rankBannerResults(results, sceneId);
    return { ...base, reason: !best ? 'no-banner' : best.ok ? (live ? null : 'stream-offline') : best.reason };
  }
  /** Every channel with the discount now: only entries whose key billing can still read. */
  function showing(): Array<{ channelId: string; since: number; design: string }> {
    const at = now();
    return [...verified].filter(([, entry]) => at - entry.savedAt < BANNER_KEY_TTL_S * 1000).map(([channelId, entry]) => ({ channelId, since: entry.since, design: entry.design }));
  }
  /** The server is closing: sessions end and keys go (best effort). */
  async function close(): Promise<void> {
    for (const channel of [...verified.keys()]) await end(channel, 'shutdown');
    for (const channel of [...stale]) await store.del(channel).then(() => stale.delete(channel), () => {});
    graced.clear();
  }
  return { tick, status, showing, restore, close, verified: (channel: string) => verified.get(channel), get lastTick() { return lastTick; } };
}

/** Mongo `brand_banner_sessions`: when a channel's banner was verified, for the owner's spot checks (400 days). */
interface BannerSession { channelId: string; sceneId: string; design: string; startedAt: Date; endedAt: Date | null; endReason?: string }
const sessionSchema = new Schema<BannerSession>({ channelId: String, sceneId: String, design: String, startedAt: Date, endedAt: { type: Date, default: null }, endReason: String },
  { versionKey: false, collection: 'brand_banner_sessions' });
sessionSchema.index({ startedAt: 1 }, { expireAfterSeconds: 400 * 86_400 });
sessionSchema.index({ channelId: 1, startedAt: -1 });
sessionSchema.index({ endedAt: 1 }, { partialFilterExpression: { endedAt: null } });
export const BrandBannerSessions = model<BannerSession>('BrandBannerSession', sessionSchema);

export const liveBannerStore: BannerStore = {
  async set(channel, value) { await (await getDragonflyClient('brand-banner')).set(bannerKey(channel), JSON.stringify(value), { EX: BANNER_KEY_TTL_S }); },
  async del(channel) { await (await getDragonflyClient('brand-banner')).del(bannerKey(channel)); },
  async live() { return new Set((await getLiveChannelsByChannelIdMap()).keys()); },
  async startSession(channelId, sceneId, design, startedAt) {
    await getMongoDBConnection('brand-banner');
    return (await BrandBannerSessions.create({ channelId, sceneId, design, startedAt, endedAt: null }))._id as Types.ObjectId;
  },
  async endSession(id, endedAt, endReason) { await getMongoDBConnection('brand-banner'); await BrandBannerSessions.updateOne({ _id: id, endedAt: null }, { $set: { endedAt, endReason } }); },
  async closeOpenSessions(endedAt, endReason) {
    await getMongoDBConnection('brand-banner');
    const open = await BrandBannerSessions.find({ endedAt: null }).select('channelId').lean();
    if (open.length) await BrandBannerSessions.updateMany({ _id: { $in: open.map(row => row._id) } }, { $set: { endedAt, endReason } });
    return [...new Set(open.map(row => row.channelId))];
  }
};
export const brandBanners = createBrandBannerVerifier(liveBannerStore);
