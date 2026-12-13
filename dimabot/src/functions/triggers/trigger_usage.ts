/**
 * Growth measurements for triggers (`recordChannel` in utils/growth/enrollment.ts), from the real `$(trigger.send)`.
 *
 * A run is what set triggers off: one chat message (a command), one channel point redemption, or otherwise a single
 * `$(trigger.send)` call (timers, chat events without an ID in the AST context). The first send of a run that the API
 * accepted (an overlay output was open) counts the run once: `module_used` plus `activated`. Every accepted send
 * counts one `actions`. Refused sends (no overlay open, missing permission), unknown or disabled triggers, dashboard
 * test plays (they call the API directly) and simulations (docs assistant, command tests) are not counted.
 * Recording is fire-and-forget and never changes what the function returns.
 */
import { randomUUID } from 'node:crypto';
import { recordChannel } from '../../utils/growth/enrollment.js';

/** Runs remembered per process to count each run once (a bot restart mid-run may count it again; that is rare). */
const MAX_RUNS = 10_000;
type Recorder = typeof recordChannel;

const twitchId = (value: unknown) => typeof value === 'string' && /^[A-Za-z0-9-]{1,100}$/.test(value) ? value : undefined;
/** The Twitch ID of what ran the AST (chat message or redemption); nothing else from the event is used. */
export function triggerRunSource(eventData: unknown): string | undefined {
    if (!eventData || typeof eventData !== 'object') return undefined;
    const event = eventData as { message_id?: unknown; redeemed_at?: unknown; id?: unknown };
    const message = twitchId(event.message_id);
    if (message) return `chat:${message}`;
    const redemption = typeof event.redeemed_at === 'string' ? twitchId(event.id) : undefined;
    return redemption ? `redemption:${redemption}` : undefined;
}

function safely(fn: () => unknown): void {
    try { void Promise.resolve(fn()).catch(() => {}); } catch { /* growth is best effort */ }
}

export function createTriggerUsage(record: Recorder = recordChannel) {
    const runs = new Set<string>();
    /** One `$(trigger.send)` the API accepted. */
    return (channel: string, source: string | undefined): void => {
        if (!channel) return;
        const first = !source || !runs.has(source);
        if (source && first) {
            if (runs.size >= MAX_RUNS) runs.clear();
            runs.add(source);
        }
        if (first) {
            const receipt = `trigger-run:${source ?? randomUUID()}`;
            safely(() => record(channel, { type: 'module_used', module: 'triggers', receipt }));
            safely(() => record(channel, { type: 'module_metric', module: 'triggers', metric: 'activated', value: 1, receipt }));
        }
        safely(() => record(channel, { type: 'module_metric', module: 'triggers', metric: 'actions', value: 1, receipt: `trigger-action:${randomUUID()}` }));
    };
}
export const recordTriggerSent = createTriggerUsage();
