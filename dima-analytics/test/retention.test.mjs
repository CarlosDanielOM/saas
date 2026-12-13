import test from 'node:test';
import assert from 'node:assert/strict';
import { makePool, migrate, BOUNDS } from '../src/store.mjs';
import { compactDay, expireMetrics } from '../src/metric-partitions.mjs';

test('legacy conversion preserves scoped rollups, rejects a bad resolution and ages each tier independently',
  { skip: !process.env.ANALYTICS_TEST }, async () => {
    assert.match(process.env.DATABASE_URL, /observability_test/);
    const pool = makePool(process.env.DATABASE_URL);
    try {
      await migrate(pool);
      const start = Date.parse('2020-03-01T00:00:00Z');
      await pool.query(`CREATE TABLE analytics_metrics_20200301 PARTITION OF analytics_metrics
        FOR VALUES FROM ('2020-03-01T00:00Z') TO ('2020-03-02T00:00Z')`);
      await pool.query(`INSERT INTO analytics_metrics
        SELECT r,'2020-03-01T23:00Z'::timestamptz,'bot','chat','message',c,'ok',2,20,10,$1::bigint[]
        FROM unnest(ARRAY[10,60,3600,999]) r CROSS JOIN unnest(ARRAY['a','b']) c`,
        [BOUNDS.map(b => b === 10 ? 2 : 0)]);
      const rows = async () => (await pool.query(`SELECT resolution,channel,count::int,histogram[3]::int AS bucket
        FROM analytics_metrics WHERE at BETWEEN '2020-03-01T00:00Z' AND '2020-03-01T23:59Z'
        ORDER BY resolution,channel`)).rows;
      const other = await pool.connect();
      try {
        await other.query('BEGIN; SELECT pg_advisory_xact_lock(3210, 1)');
        assert.equal(await compactDay(pool, '20200301', start + 26 * 3600000), false);
      } finally { await other.query('ROLLBACK'); other.release(); }
      await assert.rejects(compactDay(pool, '20200301', start + 26 * 3600000));
      assert.equal((await rows()).length, 8);
      await pool.query("DELETE FROM analytics_metrics_20200301 WHERE resolution=999");
      await pool.query(`INSERT INTO analytics_metrics SELECT 86400,'2020-03-01T00:00Z'::timestamptz,
        'bot','chat','message','missing','ok',1,0,0,'{}'::bigint[]`);
      await assert.rejects(compactDay(pool, '20200301', start + 26 * 3600000), /Incomplete hourly history/);
      await pool.query("DELETE FROM analytics_metrics_20200301 WHERE resolution=86400");
      await compactDay(pool, '20200301', start + 26 * 3600000);
      await compactDay(pool, '20200301', start + 26 * 3600000);
      await pool.query(`INSERT INTO analytics_metrics SELECT 10,'2020-03-01T20:00Z'::timestamptz,
        'bot','chat','message','a','ok',1,0,0,'{}'::bigint[]`);
      assert.equal((await rows()).length,9);
      for (const [hours, expected] of [[27,[10,60,3600,86400]],[31,[60,3600,86400]],
        [24*9,[3600,86400]],[24*92,[86400]],[24*367,[]]]) {
        await expireMetrics(pool, start + hours * 3600000);
        assert.deepEqual(await rows(), expected.flatMap(resolution =>
          ['a','b'].map(channel => ({resolution,channel,count:2,bucket:2}))));
      }
    } finally {
      try { await pool.query('DROP TABLE IF EXISTS analytics_metrics_20200301'); }
      finally { await pool.end(); }
    }
  });
