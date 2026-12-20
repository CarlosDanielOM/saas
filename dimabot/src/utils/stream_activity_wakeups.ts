import { createClient, type RedisClientOptions } from 'redis';
import { cacheConfigured } from './databases/redis_connection.js';
import { DomainEventWakeups, type DomainEventWakeupClient } from './domain_event_wakeups.js';

/** The Go stream-activity worker listens here. The payload is always '1': a hint carries no data. */
export const STREAM_ACTIVITY_WAKE = 'stream-activity:ready';

type WakeClient = Omit<DomainEventWakeupClient, 'subscribe'>;
type ClientFactory = (options: RedisClientOptions) => WakeClient;

/**
 * Wakes the stream projector after a new outbox row is journaled. It reuses the domain-event hint
 * lifecycle (deferred connection, one command and one pending bit, 500 ms deadlines, cooldown after
 * a failure, idle close) and the shared DOMAIN_EVENTS_WAKEUPS_ENABLED switch; only the topic differs.
 * Never awaited: a lost hint leaves the projector's Mongo poll in charge.
 */
export class StreamActivityWakeups {
    private readonly wakeups: DomainEventWakeups;
    constructor(create: ClientFactory = createClient) {
        this.wakeups = new DomainEventWakeups({ createClient: options => {
            const client = create(options);
            return { connect: () => client.connect(), publish: () => client.publish(STREAM_ACTIVITY_WAKE, '1'),
                subscribe: () => Promise.reject(new Error('stream activity hints are publish-only')),
                on: (event, listener) => client.on(event, listener), destroy: () => client.destroy(), unref: () => client.unref?.() };
        } });
    }
    notify(): void {
        // No connection creation, network await or provider work on this call stack.
        if (cacheConfigured()) this.wakeups.publish();
    }
    stop(): void { this.wakeups.stop(); }
}

export const streamActivityWakeups = new StreamActivityWakeups();
