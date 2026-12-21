// Run through the analytics image on synthetic data only. Redis and PostgreSQL
// are in-memory stand-ins. Only MongoDB receives network traffic.
import { readFileSync } from 'node:fs';
import assert from 'node:assert/strict';
import { createChannelNames } from './src/channel-names.mjs';
import { createCollectors } from './src/collectors.mjs';

const { scratch, monitor } = JSON.parse(readFileSync(0));
assert.match(scratch, /^saas_lab_[0-9a-f]{24}$/);
if (!/^[a-f0-9]{48}$/.test(monitor)) throw new Error('Invalid test login');
const mongoUrl = 'mongodb://' + scratch + '_monitor:' + monitor +
  '@10.10.0.21:27017/' + scratch + '?authSource=admin&replicaSet=rs0';
const redis = { info: async () => '', get: async () => null, lLen: async () => 0,
  scan: async () => ({ cursor: '0', keys: [] }), multi: () => ({ hGet() {}, exec: async () => [null] }) };
let samples;
const pool = { query: async (sql, params) => {
  if (sql.startsWith('INSERT INTO analytics_resources')) samples = JSON.parse(params[1]);
  return { rows: [{}] };
} };
const collector = createCollectors({ pool, redis, config: { mongoUrl } });
const names = createChannelNames({ redis, mongoUrl });
try {
  await collector.sample();
  for (const name of ['collector_up', 'connections', 'dataSize', 'indexSize']) {
    assert(samples.some(row => row.service === 'mongodb' && row.name === name && row.value > 0));
  }
  assert.equal((await names.resolve(['lab'])).lab, 'Lab');
  console.log('Analytics collector and uncached channel lookup passed');
} catch {
  console.error('Analytics fixture failed');
  process.exitCode = 1;
} finally {
  await collector.close();
  await names.close();
}
