import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { BOUNDS, ingest, makePool, migrate, overview, rangeQuery } from '../src/store.mjs';

const ranges = [[15,10], [60,10], [360,60], [1440,60], [10080,3600], [43200,3600], [525600,86400]];
test('overview chooses a retained tier for each supported range', () => {
  for (const [minutes,resolution] of ranges) assert.deepEqual(rangeQuery({ minutes }), { minutes, resolution });
  assert.throws(() => rangeQuery({ minutes: 525601 }), { status: 400 });
});

const integration = { skip: !process.env.ANALYTICS_TEST };
function testPool() {
  assert.equal(new URL(process.env.DATABASE_URL).pathname, '/observability_test');
  return makePool(process.env.DATABASE_URL);
}
const histogram = value => BOUNDS.map((_, i) => Number(i === BOUNDS.findIndex(limit => value <= limit)));

test('compact ingestion preserves peaks, resets, latency and scoped counts at all tiers', integration, async () => {
  const pool = testPool();
  const channel = randomUUID(), hidden = randomUUID();
  const grant = { channels: [channel], services: ['cron'] };
  const base = Math.floor(Date.now() / 60000) * 60000 - 60000;
  const metric = (second, kind, name, value, outcome = 'ok') => ({
    at: base + second * 1000, kind, name, channel, outcome, count: 1, sum: value, max: value, histogram: histogram(value),
  });
  const batch = (service, metrics) => ({ version: 1, id: randomUUID(), service, instance: 'fixture', metrics, spans: [], logs: [] });
  const runtime = (second, value) => metric(second, 'runtime', 'process.telemetry_dropped', value);
  const http = metric(20, 'http', 'route', 25);
  try {
    await migrate(pool);
    const first = batch('cron', [
      runtime(20, 9), runtime(10, 4),
      metric(10, 'runtime', 'process.event_loop_p99_ms', 986), metric(40, 'runtime', 'process.event_loop_p99_ms', 2),
      ...['worker','queue_run'].flatMap(kind => [metric(10, kind, 'pass', 0, 'idle'), metric(20, kind, 'pass', 5)]),
      ...['database','cache'].flatMap(kind => [metric(10, kind, 'op', 5), metric(30, kind, 'op', 10, 'error')]),
      http, { ...http, channel: hidden }, { ...runtime(50, 999), channel: hidden },
    ]);
    assert.equal(await ingest(pool, first), true);
    assert.equal(await ingest(pool, first), false);
    await ingest(pool, batch('cron', [runtime(50, 0), metric(40, 'cache', 'op', 25)]));
    await ingest(pool, batch('cron', [runtime(40, 10)])); // Arrived after the reset.
    for (const service of ['api','bot']) {
      await ingest(pool, batch(service, [runtime(20, 7), runtime(10, 8), runtime(30, 2), http]));
      const { rows } = await pool.query(`SELECT at,count::int,max,sample_at,sample_value FROM analytics_metrics
        WHERE channel=$1 AND service=$2 AND kind='runtime' AND resolution=10 ORDER BY at`, [channel, service]);
      assert.deepEqual(rows, [
        { at: new Date(base), count: 2, max: 8, sample_at: new Date(base + 20000), sample_value: 7 },
        { at: new Date(base + 30000), count: 1, max: 2, sample_at: new Date(base + 30000), sample_value: 2 },
      ]);
      const short = await overview(pool, { channels: [channel], services: [service] }, { minutes: 15, kind: 'runtime' });
      assert.deepEqual(short.groups.map(g => [g.count,g.max,g.lastValue]), [[3,8,2]]);
      assert.deepEqual(short.timeline, []);
    }
    const fine = await pool.query(`SELECT kind,outcome FROM analytics_metrics
      WHERE channel=$1 AND service='cron' AND resolution=10 ORDER BY kind`, [channel]);
    assert.deepEqual(fine.rows.map(r => [r.kind,r.outcome]), [
      ['cache','error'], ['database','error'], ['http','ok'], ['queue_run','ok'], ['worker','ok'],
    ]);
    const stored = await pool.query(`SELECT resolution,cardinality(histogram) AS bins FROM analytics_metrics
      WHERE channel=$1 AND service='cron' AND name='process.telemetry_dropped' ORDER BY resolution`, [channel]);
    assert.deepEqual(stored.rows.map(r => [r.resolution,r.bins]), [[60,0], [3600,0], [86400,0]]);
    for (const [minutes,resolution] of ranges) {
      const result = await overview(pool, grant, { minutes });
      assert.equal(result.resolution, resolution);
      assert.equal(result.http.count, 1);
      assert.equal(result.timeline.length, 1);
      assert.equal(result.timeline[0].httpRps, 1 / Math.max(60, resolution));
      assert.equal(result.groups.length, 7);
      assert(result.groups.every(g => g.service === 'cron' && g.channel === channel));
      const dropped = result.groups.find(g => g.name === 'process.telemetry_dropped');
      assert.deepEqual([dropped.count, dropped.sum, dropped.max, dropped.lastValue, dropped.p95], [4,23,10,0,null]);
      assert.equal(dropped.lastAt.getTime(), base + 50000);
      assert.equal(result.lastAt.getTime(), base + 50000);
      const lag = result.groups.find(g => g.name === 'process.event_loop_p99_ms');
      assert.deepEqual([lag.max, lag.lastValue, lag.p95], [986,2,1000]);
      for (const [kind,count,errors,p95] of [['worker',2,0,5], ['queue_run',2,0,5], ['database',2,1,10], ['cache',3,1,25]]) {
        const row = result.groups.find(g => g.kind === kind);
        assert.deepEqual([row.count,row.errors,row.p95], [count,errors,p95]);
      }
    }
    for (const filter of [{ channel: hidden }, { service: 'api' }]) {
      const result = await overview(pool, grant, { minutes: 15, ...filter });
      assert.deepEqual(result.groups, []);
      assert.deepEqual(result.timeline, []);
    }
  } finally {
    try { await pool.query('DELETE FROM analytics_metrics WHERE channel=ANY($1::text[])', [[channel, hidden]]); }
    finally { await pool.end(); }
  }
});

test('legacy fine readings and days without a daily rollup are read exactly once', integration, async () => {
  const pool = testPool(), db = await pool.connect();
  const grant = { channels: ['fixture'], services: ['cron'] };
  const minute = Math.floor(Date.now() / 60000) * 60000 - 60000;
  const day = Math.floor(minute / 86400000) * 86400000;
  try {
    // Keep historical dates independent of the test database's partition horizon.
    await migrate(pool);
    await db.query('CREATE TEMP TABLE analytics_metrics (LIKE public.analytics_metrics INCLUDING ALL) PARTITION BY RANGE (at)');
    for (const offset of [1,2]) {
      const start = new Date(day - offset * 86400000).toISOString();
      const end = new Date(day - (offset - 1) * 86400000).toISOString();
      const suffix = start.slice(0,10).replaceAll('-', '');
      await db.query(`CREATE TEMP TABLE analytics_metrics_${suffix} PARTITION OF analytics_metrics
        FOR VALUES FROM ('${start}') TO ('${end}')`);
    }
    await db.query('CREATE TEMP TABLE converted PARTITION OF analytics_metrics DEFAULT');
    const insert = (resolution, at, kind, value) => db.query(`INSERT INTO analytics_metrics
      VALUES ($1,$2,'cron',$3,'legacy','fixture','ok',1,$4,$4,$5::bigint[])`,
      [resolution, new Date(at), kind, value, histogram(value)]);
    await insert(60, minute, 'runtime', 5);
    await insert(10, minute + 40000, 'runtime', 0);
    const short = await overview(db, grant, { minutes: 15 });
    assert.equal(short.groups.length, 1);
    assert.equal(short.groups[0].count, 1);
    assert.equal(short.groups[0].lastValue, 0);
    assert.equal(short.groups[0].lastAt.getTime(), minute + 40000);
    await insert(86400, day, 'http', 25);
    await insert(3600, day, 'http', 500); // Converted days need only their daily row.
    await insert(3600, day - 3600000, 'http', 10);
    await insert(86400, day - 86400000, 'http', 1); // Partial deployment day.
    await insert(3600, day - 2*86400000, 'http', 5); // No daily row yet.
    const year = await overview(db, grant, { minutes: 525600 });
    assert.equal(year.http.count, 3);
    assert.equal(year.http.sum, 40);
    assert.deepEqual(year.timeline.map(t => [t.at, t.http]), [[day - 2*86400000, 1], [day - 86400000, 1], [day, 1]]);
  } finally { db.release(); await pool.end(); }
});
