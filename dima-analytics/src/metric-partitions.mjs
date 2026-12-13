// The existing time-partitioned parent stays queryable throughout conversion.
// A leaf day is legacy. A partitioned day has independently expiring tiers.
const HOUR = 3600000, DAY = 24 * HOUR;
function midnight(day) {
  if (!/^\d{8}$/.test(day)) throw Error('Invalid metric date');
  const start = Date.parse(`${day.slice(0,4)}-${day.slice(4,6)}-${day.slice(6)}T00:00:00Z`);
  if (suffix(start) !== day) throw Error('Invalid metric date');
  return start;
}
const suffix = ms => new Date(ms).toISOString().slice(0,10).replaceAll('-', '');
const stamp = ms => `'${new Date(ms).toISOString()}'`;
const bounds = (start, width) => `FOR VALUES FROM (${stamp(start)}) TO (${stamp(start + width)})`;

export async function legacyDays(pool) {
  const { rows } = await pool.query(`SELECT right(c.relname,8) AS day FROM pg_inherits i
    JOIN pg_class c ON c.oid=i.inhrelid WHERE i.inhparent='analytics_metrics'::regclass
    AND c.relkind='r' AND c.relname ~ '^analytics_metrics_[0-9]{8}$' ORDER BY 1`);
  return rows.map(({day}) => day);
}

async function transaction(pool, fn) {
  const db = await pool.connect();
  try {
    await db.query("BEGIN; SET LOCAL lock_timeout='750ms'; SET LOCAL statement_timeout='90s'; SET LOCAL max_parallel_workers_per_gather=0");
    const result = await fn(db);
    await db.query('COMMIT');
    return result;
  } catch (error) {
    await db.query('ROLLBACK').catch(() => {});
    throw error;
  } finally { db.release(); }
}

async function prepare(db, day, now) {
  const start = midnight(day), end = start + DAY, table = 'metric_stage_' + day;
  // A validated bound avoids a table scan while attaching under the parent lock.
  const statements = [`CREATE TABLE ${table} (LIKE analytics_metrics INCLUDING INDEXES,
    CHECK (at >= ${stamp(start)} AND at < ${stamp(end)})) PARTITION BY LIST (resolution)`];
  for (const [resolution, lifetime] of [[86400,365*DAY],[3600,90*DAY],[60,7*DAY],[10,6*HOUR]]) {
    if (end + lifetime <= now) continue;
    const tier = `metric_tier_${day}_${resolution}`;
    statements.push(`CREATE TABLE ${tier} PARTITION OF ${table} FOR VALUES IN (${resolution})` +
      (resolution === 10 ? ' PARTITION BY RANGE (at)' : ''));
    if (resolution === 10) for (let h=0; h<24; h++) {
      const hour = start + h*HOUR;
      if (hour + HOUR + lifetime > now)
        statements.push(`CREATE TABLE metric_fine_${day}_${h} PARTITION OF ${tier} ${bounds(hour,HOUR)}`);
    }
  }
  await db.query(statements.join(';'));
  return table;
}

async function attach(db, day, table) {
  await db.query(`ALTER TABLE ${table} RENAME TO analytics_metrics_${day};
    ALTER TABLE analytics_metrics ATTACH PARTITION analytics_metrics_${day} ${bounds(midnight(day),DAY)}`);
}

export async function ensureMetricDays(pool, now) {
  for (let offset=-1; offset<=2; offset++) {
    const day = suffix(now + offset*DAY);
    if ((await pool.query('SELECT to_regclass($1) AS present',['analytics_metrics_'+day])).rows[0].present) continue;
    await transaction(pool, async db => {
      const table = await prepare(db, day, now);
      await attach(db, day, table);
    });
  }
}

export async function expireMetrics(pool, now = Date.now()) {
  const { rows } = await pool.query(`SELECT c.relname FROM pg_partition_tree('analytics_metrics') t
    JOIN pg_class c ON c.oid=t.relid WHERE c.relkind IN ('r','p') AND
    c.relname ~ '^(metric_fine_[0-9]{8}_[0-9]{1,2}|metric_tier_[0-9]{8}_(60|3600|10)|analytics_metrics_[0-9]{8})$'
    ORDER BY t.level DESC`);
  for (const {relname} of rows) {
    const [,type,day,id] = /^(metric_fine|metric_tier|analytics_metrics)_(\d{8})(?:_(\d+))?$/.exec(relname);
    const start = midnight(day);
    const deadline = type === 'metric_fine' ? start + (Number(id)+7)*HOUR :
      start + DAY + (type === 'analytics_metrics' ? 365*DAY : {10:6*HOUR,60:7*DAY,3600:90*DAY}[id]);
    if (deadline > now) continue;
    try {
      await transaction(pool, db => db.query(`DROP TABLE IF EXISTS ${relname}`));
    } catch (error) {
      if (!['55P03','57014'].includes(error.code)) throw error;
      console.warn('Metric expiry deferred until next pass',relname,error.code);
    }
  }
}

// Only closed UTC days beyond the one-hour ingestion window can be rewritten.
// Keep the original attached until every retained row and rollup has passed.
export async function compactDay(pool, day, now = Date.now()) {
  const start = midnight(day), end = start + DAY;
  if (end + HOUR > now || end + 365*DAY <= now) throw Error('Outside compaction window');
  return transaction(pool, async db => {
    // Serialize the scheduled and manual passes without blocking ingestion.
    const lock = await db.query('SELECT pg_try_advisory_xact_lock(3210, 1) AS acquired');
    if (!lock.rows[0].acquired || !(await legacyDays(db)).includes(day)) return false;
    await db.query("SET LOCAL work_mem='32MB'");
    const old = 'analytics_metrics_' + day;
    await db.query(`LOCK TABLE ONLY ${old} IN SHARE MODE`);
    if (!(await legacyDays(db)).includes(day)) return false;
    const table = await prepare(db,day,now);
    const fineCutoff = Math.floor(now/HOUR)*HOUR - 6*HOUR;
    const keep = `(resolution=3600 AND ${end + 90*DAY > now}) OR
      (resolution=60 AND ${end + 7*DAY > now}) OR (resolution=10 AND at>=${stamp(fineCutoff)})`;
    // Probe the gaps in the leading index key instead of walking a day of expired samples.
    const invalid = await db.query(`SELECT 1 FROM ${old} WHERE resolution < 10
      OR resolution BETWEEN 11 AND 59 OR resolution BETWEEN 61 AND 3599
      OR resolution BETWEEN 3601 AND 86399 OR resolution > 86400 LIMIT 1`);
    if (invalid.rowCount) throw Error('Unexpected legacy resolution');
    await db.query(`INSERT INTO ${table} SELECT * FROM ${old} WHERE ${keep}`);
    const histogram = Array.from({length:16},(_,i)=>`sum(histogram[${i+1}])`).join(',');
    // Rebuild even a partial deployment-day aggregate from complete hourly rows.
    const daily = `SELECT 86400,${stamp(start)}::timestamptz,service,kind,name,channel,outcome,
      sum(count)::bigint,sum(sum),max(max),
      CASE WHEN kind='runtime' AND right(name,3)<>'_ms' THEN '{}'::bigint[] ELSE ARRAY[${histogram}]::bigint[] END,
      max(coalesce(sample_at,at)),(array_agg(coalesce(sample_value,sum/count) ORDER BY at DESC))[1]
      FROM ${old} WHERE resolution=3600 GROUP BY service,kind,name,channel,outcome`;
    await db.query(`INSERT INTO ${table} ${daily}`);
    // A partial daily bucket must be a subset of its hourly source. Refuse
    // conversion if any series is missing or would lose observations.
    const incomplete = await db.query(`SELECT 1 FROM ${old} a LEFT JOIN ${table} b
      USING (resolution,at,service,kind,name,channel,outcome)
      WHERE a.resolution=86400 AND (b.count IS NULL OR b.count<a.count OR b.max<a.max) LIMIT 1`);
    if (incomplete.rowCount) throw Error('Incomplete hourly history');
    const mismatch = await db.query(`WITH expected AS (SELECT * FROM ${old} WHERE ${keep} UNION ALL ${daily})
      SELECT 1 FROM expected a FULL JOIN ${table} b USING (resolution,at,service,kind,name,channel,outcome)
      WHERE a.count IS DISTINCT FROM b.count OR a.max IS DISTINCT FROM b.max
        OR a.histogram IS DISTINCT FROM b.histogram OR a.sample_at IS DISTINCT FROM b.sample_at
        OR a.sample_value IS DISTINCT FROM b.sample_value OR abs(a.sum-b.sum)>1e-10*greatest(1,a.sum) LIMIT 1`);
    if (mismatch.rowCount) throw Error('Metric copy mismatch');
    await db.query(`ALTER TABLE analytics_metrics DETACH PARTITION ${old}; DROP TABLE ${old}`);
    await attach(db,day,table);
    return true;
  });
}
