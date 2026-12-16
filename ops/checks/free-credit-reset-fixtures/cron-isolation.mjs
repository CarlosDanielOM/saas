// Keep the real supervisor and child lifecycle, without opening every unrelated
// worker's Mongo connection pool. The check itself spawns the real reset worker.
import { appendFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import { spawn } from 'node:child_process';

if (process.argv[1]?.endsWith('/dist/workers/cron.index.js') && process.env.FREE_CREDIT_RESET_CHECK_INERT_CRON === 'true') {
  const mongo = new URL(process.env.MONGO_URI);
  if (mongo.hostname !== 'mongo' || mongo.pathname !== '/saas_ops_free_credit_reset_test') {
    throw new Error('Free reset fixture requires disposable MongoDB');
  }
  const record = data => appendFileSync('/tmp/free-credit-reset-cron.jsonl', JSON.stringify(data) + '\n');
  record({ type: 'boot' });
  globalThis.__freeCreditResetCheckSpawn = (_command, _args, options) => {
    record({ type: 'spawn', inert: true, worker: options.env.CRON_WORKER_NAME });
    return spawn(process.execPath, ['-e', 'setInterval(() => {}, 60000)'], { ...options, env: { NODE_OPTIONS: '' } });
  };
  registerHooks({
    resolve(specifier, context, nextResolve) {
      if (specifier === 'node:child_process' && context.parentURL?.endsWith('/dist/workers/cron.index.js')) {
        return { url: 'data:text/javascript,export const spawn = globalThis.__freeCreditResetCheckSpawn', shortCircuit: true };
      }
      return nextResolve(specifier, context);
    },
  });
}
