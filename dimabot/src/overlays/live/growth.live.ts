/**
 * Growth measurements for Overlay Studio (`recordChannel` in utils/growth/enrollment.ts): OBS source sessions, their
 * connected time and published layers, alert deliveries and alert setup saves. Recording is fire-and-forget: nothing
 * here throws into, waits for or changes delivery. Only real sources count: the Studio editor's preview never opens an
 * overlay socket, and Studio/assistant tests are left out by their callers.
 *
 * A source session is one OBS page (peer key = overlay + browser client) from its first connection until its reconnect
 * lease ends; `since` survives reconnects and API restarts. A session is reported by the process it started in (a
 * session restored after an API restart was reported before it), so a restart's reconnect wave sends no repeats.
 * Connected time is sent in windows of at most an hour and when the session ends; each window has its own receipt, so
 * no second is sent twice.
 */
import { createHash } from 'node:crypto';
import { recordChannel } from '../../utils/growth/enrollment.js';

/** Longest connected-time window before it is sent (sessions in OBS can stay open for days). */
export const OVERLAY_USAGE_WINDOW_MS = 3_600_000;
/** Windows sent per 15 s sweep: `recordChannel` drops calls past 64 in flight, so sources that connected together spread out. */
export const OVERLAY_FLUSHES_PER_SWEEP = 16;
const MAX_VALUE = 1_000_000_000;

type Recorder = typeof recordChannel;
/** What a connected OBS page is (connections.live.ts `Peer`), structurally. */
export interface OverlaySource { key: string; channel: string; since: number; state: { snapshot: { widgets: ReadonlyArray<{ visible: boolean }> } } }
interface Meter { channel: string; since: number; session: string; from: number; accrued: number; connectedAt?: number }

/** Keeps a growth failure (bad milestone, missing runtime) away from the overlay path that reported it. */
function safely(fn: () => unknown): void {
  try { void Promise.resolve(fn()).catch(() => {}); } catch { /* growth is best effort */ }
}
/** The peer key carries the overlay's public ID (a link secret): only its hash becomes part of a receipt. */
export const overlaySession = (key: string, since: number) => 'overlay-session:' + createHash('sha256').update(`${key}\n${since}`).digest('hex');

export function createOverlayUsage(record: Recorder = recordChannel, now: () => number = Date.now) {
  const meters = new Map<string, Meter>(), startedAt = now();
  function flush(meter: Meter, at: number) {
    const ms = meter.accrued + (meter.connectedAt === undefined ? 0 : Math.max(0, at - meter.connectedAt));
    const value = Math.min(Math.floor(ms / 1000), MAX_VALUE);
    const receipt = `${meter.session}/${meter.from}`;
    if (value >= 1) safely(() => record(meter.channel, { type: 'module_metric', module: 'overlays', metric: 'active_seconds', value, receipt, occurredAt: new Date(at) }));
    meter.from = at; meter.accrued = 0;
    if (meter.connectedAt !== undefined) meter.connectedAt = at;
  }
  function end(key: string, at: number) {
    const meter = meters.get(key); if (!meter) return;
    meters.delete(key); flush(meter, at);
  }
  return {
    /** A page's socket connected (new session, reconnect, or the first connection after an API restart). */
    connected(source: OverlaySource) {
      const at = now();
      let meter = meters.get(source.key);
      if (meter && meter.since !== source.since) { end(source.key, at); meter = undefined; }
      if (!meter) {
        meter = { channel: source.channel, since: source.since, session: overlaySession(source.key, source.since), from: at, accrued: 0 };
        meters.set(source.key, meter);
        if (source.since < startedAt) { meter.connectedAt = at; return; }
        // Stable content per session (start time, layers at first sight), should the engine ever see it twice.
        const receipt = meter.session, occurredAt = new Date(source.since), channel = source.channel;
        // Runs inside the socket's connect path: a malformed snapshot must never throw there.
        const widgets = source.state?.snapshot?.widgets;
        const layers = Array.isArray(widgets) ? Math.min(widgets.filter(w => w?.visible === true).length, MAX_VALUE) : 0;
        safely(() => record(channel, { type: 'module_used', module: 'overlays', receipt, occurredAt }));
        safely(() => record(channel, { type: 'module_metric', module: 'overlays', metric: 'connected', value: 1, receipt, occurredAt }));
        if (layers >= 1) safely(() => record(channel, { type: 'module_metric', module: 'overlays', metric: 'component', value: layers, receipt, occurredAt }));
      }
      if (meter.connectedAt === undefined) meter.connectedAt = at;
    },
    /** The socket dropped; the session lives on through its reconnect lease, without counting the gap. */
    disconnected(key: string) {
      const meter = meters.get(key); if (!meter || meter.connectedAt === undefined) return;
      meter.accrued += Math.max(0, now() - meter.connectedAt); meter.connectedAt = undefined;
    },
    /** The session ended (lease expired, overlay revoked or the server closes): its last window goes out. */
    ended(key: string) { end(key, now()); },
    /** Part of the 15 s sweep: windows that reached an hour go out. */
    sweep() {
      const at = now(); let budget = OVERLAY_FLUSHES_PER_SWEEP;
      for (const meter of meters.values()) {
        if (at - meter.from < OVERLAY_USAGE_WINDOW_MS) continue;
        if (budget-- <= 0) break;
        flush(meter, at);
      }
    },
    endAll() { const at = now(); for (const key of [...meters.keys()]) end(key, at); },
    size: () => meters.size,
  };
}
export const overlayUsage = createOverlayUsage();

/**
 * A Twitch alert from the event log reached `sources` OBS pages (connected, or inside their reconnect lease). One use
 * per alert; its receipt is the event log row, so the same alert is never counted twice. Tests (platform `other`) never
 * come through here.
 */
export function recordAlertDelivered(channel: string, eventId: string, journaledAt: Date, sources: number, record: Recorder = recordChannel): void {
  if (!channel || !eventId || !(sources >= 1)) return;
  const receipt = `alert:${eventId}`, occurredAt = journaledAt;
  safely(() => record(channel, { type: 'module_used', module: 'alerts', receipt, occurredAt }));
  safely(() => record(channel, { type: 'module_metric', module: 'alerts', metric: 'delivered', value: Math.min(Math.floor(sources), MAX_VALUE), receipt, occurredAt }));
}

function canonical(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(canonical);
  if (!value || typeof value !== 'object') return value;
  const object = value as { [key: string]: unknown };
  return Object.fromEntries(Object.keys(object).sort().filter(key => object[key] !== undefined).map(key => [key, canonical(object[key])]));
}
/**
 * The alert setup of a Studio state (alert designs and alert layers), key-order independent, so a Studio save that
 * leaves alerts as they were is not an alert setup save. Never throws (it runs inside the save): unreadable is ''.
 */
export function alertSetup(state: { designs: unknown; scenes: ReadonlyArray<{ widgets: ReadonlyArray<{ kind: string }> }> }): string {
  try { return JSON.stringify(canonical([state.designs, state.scenes.map(scene => scene.widgets.filter(widget => widget.kind === 'alert'))])); }
  catch { return ''; }
}
