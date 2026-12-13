/**
 * Growth measurements for pets (`recordChannel` in utils/growth/enrollment.ts). Recording is fire-and-forget: it never
 * throws into, waits for or changes a pet request, socket or settings save.
 *
 * - Interaction: a pet request whose speech started and played to its end (`completed` with `playbackStarted`):
 *   `$(pet.talk)`, `$(pet.ask)`, Read-TTS through the pet and desktop AI replies. One use and one `interactions` each,
 *   receipt = request ID (the terminal update is atomic, so it happens once). Cancelled, failed or expired requests
 *   do not count.
 * - Session: the time a channel has at least one pet player connected (OBS browser source or desktop app). A gap of up
 *   to two minutes (reconnects, OBS scene switches) keeps the same session. One `sessions` per session; connected time
 *   (`active_seconds`) is sent per window of at most an hour and when the session ends. Sockets do not survive an API
 *   restart, so a restart starts a new session.
 */
import { randomUUID } from 'node:crypto';
import { recordChannel } from '../utils/growth/enrollment.js';

export const PET_SESSION_GRACE_MS = 120_000;
export const PET_USAGE_WINDOW_MS = 3_600_000;
/** Windows sent per sweep: `recordChannel` drops calls past 64 in flight. */
export const PET_FLUSHES_PER_SWEEP = 16;
const MAX_VALUE = 1_000_000_000;
type Recorder = typeof recordChannel;
interface Timers { set(fn: () => void, ms: number): unknown; clear(handle: unknown): void }
interface Session { channel: string; receipt: string; peers: number; from: number; accrued: number; connectedAt?: number; ending?: unknown }

function safely(fn: () => unknown): void {
    try { void Promise.resolve(fn()).catch(() => {}); } catch { /* growth is best effort */ }
}
const defaultTimers: Timers = {
    set: (fn, ms) => { const handle = setTimeout(fn, ms); handle.unref?.(); return handle; },
    clear: handle => clearTimeout(handle as ReturnType<typeof setTimeout>),
};

/** A finished pet request (pets/state.ts `finishRequest`): counts only speech that was heard to its end. */
export function recordPetInteraction(request: { _id: string; channelId?: string; playbackStarted?: boolean }, status: string, record: Recorder = recordChannel): void {
    if (status !== 'completed' || request.playbackStarted !== true || !request.channelId || !request._id) return;
    const channel = request.channelId, receipt = `pet-request:${request._id}`;
    safely(() => record(channel, { type: 'module_used', module: 'pets', receipt }));
    safely(() => record(channel, { type: 'module_metric', module: 'pets', metric: 'interactions', value: 1, receipt }));
}

export function createPetUsage(record: Recorder = recordChannel, now: () => number = Date.now, timers: Timers = defaultTimers) {
    /** By pet owner (one pet per owner). */
    const sessions = new Map<string, Session>();
    function flush(session: Session, at: number) {
        const ms = session.accrued + (session.connectedAt === undefined ? 0 : Math.max(0, at - session.connectedAt));
        const value = Math.min(Math.floor(ms / 1000), MAX_VALUE);
        const receipt = `${session.receipt}/${session.from}`, channel = session.channel;
        if (value >= 1) safely(() => record(channel, { type: 'module_metric', module: 'pets', metric: 'active_seconds', value, receipt, occurredAt: new Date(at) }));
        session.from = at; session.accrued = 0;
        if (session.connectedAt !== undefined) session.connectedAt = at;
    }
    function end(ownerId: string, at = now()) {
        const session = sessions.get(ownerId); if (!session) return;
        if (session.ending !== undefined) timers.clear(session.ending);
        sessions.delete(ownerId); flush(session, at);
    }
    return {
        /** A pet player socket was accepted (after authentication and connection limits). */
        connected(ownerId: string, channel: string) {
            if (!ownerId || !channel) return;
            const at = now();
            let session = sessions.get(ownerId);
            if (session && session.channel !== channel) { end(ownerId, at); session = undefined; }
            if (!session) {
                session = { channel, receipt: `pet-session:${randomUUID()}`, peers: 0, from: at, accrued: 0 };
                sessions.set(ownerId, session);
                const receipt = session.receipt;
                safely(() => record(channel, { type: 'module_metric', module: 'pets', metric: 'sessions', value: 1, receipt, occurredAt: new Date(at) }));
            }
            if (session.ending !== undefined) { timers.clear(session.ending); session.ending = undefined; }
            if (session.peers++ === 0) session.connectedAt = at;
        },
        /** A pet player socket closed; the last one starts the grace period. */
        disconnected(ownerId: string) {
            const session = sessions.get(ownerId); if (!session || session.peers === 0) return;
            if (--session.peers > 0) return;
            const at = now();
            if (session.connectedAt !== undefined) session.accrued += Math.max(0, at - session.connectedAt);
            session.connectedAt = undefined;
            session.ending = timers.set(() => { if (sessions.get(ownerId) === session && session.peers === 0) end(ownerId); }, PET_SESSION_GRACE_MS);
        },
        /** Part of the 15 s socket check: windows that reached an hour go out. */
        sweep() {
            const at = now(); let budget = PET_FLUSHES_PER_SWEEP;
            for (const session of sessions.values()) {
                if (at - session.from < PET_USAGE_WINDOW_MS) continue;
                if (budget-- <= 0) break;
                flush(session, at);
            }
        },
        endAll() { const at = now(); for (const ownerId of [...sessions.keys()]) end(ownerId, at); },
        size: () => sessions.size,
    };
}
export const petUsage = createPetUsage();
