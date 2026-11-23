// Preload for the cron candidate in ops/checks/chat-log-retention.mjs: the real supervisor starts only
// the chat log retention worker; every other registered worker becomes an inert child.
import { registerHooks } from 'node:module';

globalThis.__cronCheckUnderTest = ['chat_log_retention'];
const source = `
import { spawn as actual } from 'node:child_process';
import { EventEmitter } from 'node:events';
const real = new RegExp('/(' + globalThis.__cronCheckUnderTest.join('|') + ')\\\\.worker\\\\.(js|ts)$');
export const spawn = (command, args, options) => {
    if (real.test(String(args?.[0] ?? ''))) return actual(command, args, options);
    const child = new EventEmitter();
    Object.assign(child, { pid: 0, exitCode: null, signalCode: null, kill: () => true });
    return child;
};`;
registerHooks({
    resolve(specifier, context, nextResolve) {
        if (specifier === 'node:child_process' && /\/workers\/cron\.index\.(js|ts)$/.test(context.parentURL ?? '')) {
            return { url: `data:text/javascript,${encodeURIComponent(source)}`, shortCircuit: true };
        }
        return nextResolve(specifier, context);
    },
});
