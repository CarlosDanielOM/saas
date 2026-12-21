// Writer pause contract. Nothing in the apps uses it yet: this is the shared format, the reference gate an
// app would embed (TypeScript for api/bot, a Go port for the cron supervisor) and the operator controller.
//
// State file (JSON, written atomically by the operator only):
//   { format: 'dima-writer-pause/1', state: 'open'|'draining'|'paused', epoch, changedAt, reason, checksum }
//   checksum = sha256 hex of the canonical JSON of every other field.
// Gate rules (fail closed):
//   - DIMA_WRITER_PAUSE_FILE unset → refuse startup. Rollback must retain the gate configuration.
//   - set, and the file is missing, unreadable, malformed, has a bad checksum, an unknown state, an epoch
//     lower than one already seen, or the last good read is older than staleMs → closed.
//   - only state 'open' allows new writes. 'draining' lets writes that already started finish; 'paused'
//     means the instance has acknowledged zero writes in flight.
// Acknowledgements: each instance writes ackDir/<instance>.json { instance, epoch, state, inflight, at }
// after every read. The controller declares a drain complete only when every expected instance acknowledged
// the current epoch with inflight 0 within freshMs.
import crypto from 'node:crypto';
import path from 'node:path';
import { defaultIo, writeFileAtomic } from './fs-atomic.mjs';

export const FORMAT = 'dima-writer-pause/1';
export const STATES = Object.freeze(['open', 'draining', 'paused']);
const INSTANCE_RE = /^[a-z0-9][a-z0-9_.-]{0,63}$/;

export class WriterPausedError extends Error {
    constructor(state, reason) {
        super(`Writes are paused (${state}${reason ? `: ${reason}` : ''})`);
        this.name = 'WriterPausedError';
        this.retryable = true;
        this.state = state;
    }
}

function canonical(value) {
    if (value === null || typeof value !== 'object') return JSON.stringify(value);
    return `{${Object.keys(value).sort().map((key) => `${JSON.stringify(key)}:${canonical(value[key])}`).join(',')}}`;
}

export function checksumOf(fields) {
    return crypto.createHash('sha256').update(canonical(fields)).digest('hex');
}

export function encodeState({ state, epoch, reason = '', changedAt = new Date().toISOString() }) {
    if (!STATES.includes(state)) throw new Error(`Unknown writer state ${state}`);
    if (!Number.isSafeInteger(epoch) || epoch < 1) throw new Error('Epoch must be a positive integer');
    const fields = { format: FORMAT, state, epoch, changedAt, reason: String(reason).slice(0, 200) };
    return JSON.stringify({ ...fields, checksum: checksumOf(fields) }, null, 2) + '\n';
}

/** Parse a state file. Never throws: anything doubtful comes back as { valid: false }. */
export function decodeState(text) {
    try {
        const parsed = JSON.parse(text);
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return { valid: false, why: 'not an object' };
        const { checksum, ...fields } = parsed;
        const keys = Object.keys(fields).sort().join(',');
        if (keys !== 'changedAt,epoch,format,reason,state') return { valid: false, why: 'unexpected fields' };
        if (fields.format !== FORMAT) return { valid: false, why: 'unknown format' };
        if (!STATES.includes(fields.state)) return { valid: false, why: 'unknown state' };
        if (!Number.isSafeInteger(fields.epoch) || fields.epoch < 1) return { valid: false, why: 'bad epoch' };
        if (typeof checksum !== 'string' || checksum !== checksumOf(fields)) return { valid: false, why: 'bad checksum' };
        return { valid: true, ...fields };
    } catch {
        return { valid: false, why: 'unparseable' };
    }
}

/**
 * The gate an app embeds. Call `await gate.start()` first thing at startup (before any database connection,
 * index creation, timer, queue consumer or startup job). Start only a static internal health endpoint
 * before `await gate.waitForOpen()`. Mount the parent directory so atomic renames reach replacements.
 */
export function createWriterGate({
    file = process.env.DIMA_WRITER_PAUSE_FILE,
    ackDir = process.env.DIMA_WRITER_PAUSE_ACK_DIR,
    instance,
    io = defaultIo,
    pollMs = 1_000,
    staleMs = 3_000,
    now = () => Date.now()
} = {}) {
    if (!file) throw new Error('DIMA_WRITER_PAUSE_FILE is required before startup');
    if (!path.isAbsolute(file)) throw new Error('DIMA_WRITER_PAUSE_FILE must be absolute');
    if (!ackDir || !path.isAbsolute(ackDir)) throw new Error('DIMA_WRITER_PAUSE_ACK_DIR must be an absolute path when the pause file is set');
    if (!INSTANCE_RE.test(String(instance || ''))) throw new Error('Writer gate needs an instance name like api, bot or cron.timer');

    let view = { state: 'unknown', epoch: 0, valid: false, why: 'not read yet', readAt: 0 };
    let highestEpoch = 0;
    let inflight = 0;
    let timer = null;
    let reading = null;
    let lastAck;

    function currentState() {
        if (!view.valid || now() - view.readAt > staleMs) return 'unknown';
        return view.state;
    }

    async function writeAck(snapshot) {
        if (lastAck?.state === snapshot.state && lastAck.epoch === snapshot.epoch &&
            (snapshot.state === 'open' || snapshot.inflight === lastAck.inflight) &&
            now() - Date.parse(lastAck.at) < pollMs) return;
        try {
            await writeFileAtomic(path.join(ackDir, `${instance}.json`), JSON.stringify(snapshot), { io, mode: 0o644 });
            lastAck = snapshot;
        } catch {
            // A missing acknowledgement keeps the controller from declaring the drain done: fail closed.
        }
    }

    async function readOnce() {
        let next;
        try {
            const decoded = decodeState(await io.readFile(file, 'utf8'));
            if (!decoded.valid) next = { state: 'unknown', epoch: 0, valid: false, why: decoded.why };
            else if (decoded.epoch < highestEpoch) next = { state: 'unknown', epoch: decoded.epoch, valid: false, why: 'epoch went backwards' };
            else { highestEpoch = decoded.epoch; next = { state: decoded.state, epoch: decoded.epoch, valid: true, reason: decoded.reason }; }
        } catch (error) {
            next = { state: 'unknown', epoch: 0, valid: false, why: error?.code === 'ENOENT' ? 'pause file missing' : 'pause file unreadable' };
        }
        // Same synchronous step: the view and the inflight count in the acknowledgement always match, so a
        // write that started before this read is counted and one that starts after it sees the new state.
        view = { ...next, readAt: now() };
        const snapshot = { instance, epoch: view.epoch, state: view.valid ? view.state : 'unknown', inflight, at: new Date(now()).toISOString() };
        await writeAck(snapshot);
        return view;
    }

    function refresh() {
        if (!reading) reading = readOnce().finally(() => { reading = null; });
        return reading;
    }

    const gate = {
        enabled: true,
        get inflight() { return inflight; },
        allowsWrites: () => currentState() === 'open',
        refresh,
        /** Wrap every database write, queue claim or external side effect that must stop during a pause. */
        async run(kind, fn) {
            await refresh();
            const state = currentState();
            if (state !== 'open') throw new WriterPausedError(state, view.why || view.reason || kind);
            inflight += 1;
            try { return await fn(); } finally {
                inflight -= 1;
                if (inflight === 0 && (reading || view.state !== 'open')) {
                    await reading;
                    if (view.state !== 'open') await refresh();
                }
            }
        },
        /** Startup gate: resolves only once the state is open. */
        async waitForOpen({ signal } = {}) {
            for (;;) {
                if (signal?.aborted) throw new Error('Startup aborted while writes were paused');
                await refresh();
                if (currentState() === 'open') return;
                // Not unref'd: a paused process waiting to start must stay alive even with no other handles.
                await new Promise((resolve) => setTimeout(resolve, pollMs));
            }
        },
        /** For a readiness endpoint: a paused instance is alive but not ready for traffic. */
        readiness() {
            const state = currentState();
            return { ready: state === 'open', state, epoch: view.epoch, inflight, httpStatus: state === 'open' ? 200 : 503 };
        },
        async start() {
            await refresh();
            if (!timer) { timer = setInterval(() => { void refresh(); }, pollMs); timer.unref?.(); }
        },
        async stop() {
            if (timer) clearInterval(timer);
            timer = null;
            if (reading) await reading;
        }
    };
    return gate;
}

/* ---------------- Operator controller ---------------- */

export async function readState(file, { io = defaultIo } = {}) {
    try { return decodeState(await io.readFile(file, 'utf8')); } catch (error) {
        return { valid: false, why: error?.code === 'ENOENT' ? 'missing' : 'unreadable' };
    }
}

function nextEpoch(current) {
    return Math.max((current?.valid ? current.epoch : 0) + 1, Date.now());
}

async function transition(file, allowedFrom, state, reason, io) {
    const current = await readState(file, { io });
    // 'missing' = no file at all; 'invalid' = a file exists but cannot be trusted (corrupt, unreadable).
    const condition = current.valid ? current.state : current.why === 'missing' ? 'missing' : 'invalid';
    if (!allowedFrom.includes(condition)) {
        if (!current.valid) throw new Error(`Pause file is ${condition} (${current.why}); only "close" may replace an untrusted file`);
        throw new Error(`Cannot go from ${current.state} to ${state}`);
    }
    const epoch = nextEpoch(current);
    await writeFileAtomic(file, encodeState({ state, epoch, reason }), { io, mode: 0o644 });
    return { state, epoch };
}

/** First install: writes 'open' only when no pause file exists. Never replaces a corrupt or valid file. */
export const install = (file, reason, { io = defaultIo } = {}) => transition(file, ['missing'], 'open', reason, io);
/** Stop new writes; writes already running finish. */
export const beginDrain = (file, reason, { io = defaultIo } = {}) => transition(file, ['open'], 'draining', reason, io);
/** Emergency: always allowed, from any state or an invalid file. */
export const close = (file, reason, { io = defaultIo } = {}) => transition(file, ['open', 'draining', 'paused', 'invalid', 'missing'], 'paused', reason, io);
/** Resume. Allowed from draining (cancel) and paused. */
export const release = (file, reason, { io = defaultIo } = {}) => transition(file, ['draining', 'paused'], 'open', reason, io);

/**
 * Report whether every expected instance acknowledged the current epoch with zero writes in flight.
 * `assumeStopped` lists instances the operator verified are not running (recorded, never implied).
 */
export async function drainStatus({ file, ackDir, expected, assumeStopped = [], freshMs = 5_000, skewMs = 1_000, io = defaultIo, now = Date.now() }) {
    const current = await readState(file, { io });
    const blockers = [];
    const badNames = [...(Array.isArray(expected) ? expected : []), ...assumeStopped].filter((name) => !INSTANCE_RE.test(String(name)));
    if (badNames.length) return { drained: false, state: current.valid ? current.state : 'invalid', blockers: [{ instance: '*', why: `invalid instance names: ${badNames.length}` }] };
    if (assumeStopped.some((name) => !(Array.isArray(expected) ? expected : []).includes(name))) return { drained: false, state: current.valid ? current.state : 'invalid', blockers: [{ instance: '*', why: 'assume-stopped names must be expected instances' }] };
    if (!current.valid) return { drained: false, state: 'invalid', blockers: [{ instance: '*', why: `pause file ${current.why}` }] };
    if (current.state === 'open') return { drained: false, state: 'open', epoch: current.epoch, blockers: [{ instance: '*', why: 'writes are open' }] };
    if (!Array.isArray(expected) || expected.length === 0) return { drained: false, state: current.state, epoch: current.epoch, blockers: [{ instance: '*', why: 'no expected instances given' }] };
    for (const instance of expected) {
        if (assumeStopped.includes(instance)) continue;
        let ack;
        try { ack = JSON.parse(await io.readFile(path.join(ackDir, `${instance}.json`), 'utf8')); } catch {
            blockers.push({ instance, why: 'no acknowledgement' }); continue;
        }
        const at = Date.parse(ack?.at);
        if (!ack || typeof ack !== 'object' || ack.instance !== instance) blockers.push({ instance, why: 'acknowledgement names another instance' });
        else if (ack.epoch !== current.epoch) blockers.push({ instance, why: `acknowledged epoch ${ack.epoch}, current ${current.epoch}` });
        else if (ack.state !== current.state) blockers.push({ instance, why: `acknowledged state ${ack.state}` });
        else if (ack.inflight !== 0) blockers.push({ instance, why: `${ack.inflight} writes in flight` });
        else if (!Number.isFinite(at) || at > now + skewMs) blockers.push({ instance, why: 'acknowledgement time is invalid or in the future' });
        else if (now - at > freshMs) blockers.push({ instance, why: 'acknowledgement is stale' });
    }
    return { drained: blockers.length === 0, state: current.state, epoch: current.epoch, assumedStopped: [...assumeStopped], blockers };
}

/** Draining → paused, only when drainStatus says drained. The caller re-checks acknowledgements afterwards. */
export async function pauseWhenDrained(options) {
    const status = await drainStatus(options);
    if (!status.drained || status.state !== 'draining') return { paused: false, ...status };
    const result = await transition(options.file, ['draining'], 'paused', options.reason || 'drained', options.io || defaultIo);
    return { paused: true, ...result };
}
