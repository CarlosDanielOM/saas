/**
 * Keeps a long-running service alive when one promise fails with nobody listening.
 *
 * Node's default is to exit on an unhandled rejection, and Express 4 does not catch a rejected async
 * handler: one bad request could stop the bot or the API for every channel. Call this once, after
 * startup has finished, so a failed startup still exits and is restarted.
 *
 * Not for cron workers: a worker that fails is meant to exit so the supervisor starts it again.
 */
export type RejectionLog = (entry: { service: string; error: string; stack?: string; timestamp: string }) => void;

const defaultLog: RejectionLog = entry => { console.error('Unhandled promise rejection (process kept running):', entry); };

function describe(reason: unknown): { error: string; stack?: string } {
    if (reason instanceof Error) {
        return { error: `${reason.name}: ${reason.message}`.slice(0, 500), stack: reason.stack?.slice(0, 2000) };
    }
    let text: string;
    try { text = typeof reason === 'string' ? reason : JSON.stringify(reason) ?? String(reason); } catch { text = String(reason); }
    return { error: text.slice(0, 500) };
}

export function keepRunningOnUnhandledRejection(service: string, log: RejectionLog = defaultLog): void {
    process.on('unhandledRejection', reason => {
        // The log itself must never throw or reject out of this listener (a rejection would come straight back here).
        try {
            const logged = log({ service, ...describe(reason), timestamp: new Date().toISOString() }) as unknown;
            if (logged instanceof Promise) logged.catch(() => { /* nothing left to do */ });
        } catch { /* nothing left to do */ }
    });
}
