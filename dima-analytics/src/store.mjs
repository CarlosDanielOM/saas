import { ensureMetricDays, expireMetrics, compactDay, legacyDays as pendingDays } from './metric-partitions.mjs';
import pg from 'pg';
export const BOUNDS = [1, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000, 30000, 60000, 300000, 1e12];
const text = (v, max = 100) => typeof v === 'string' && v.length <= max && !/[\u0000-\u001f]/.test(v);
const number = v => typeof v === 'number' && Number.isFinite(v) && v >= 0 && v <= 1e15;
export function validateBatch(batch, now = Date.now()) {
  if (!batch || batch.version !== 1 || !/^[a-f0-9-]{36}$/.test(batch.id || '') || !text(batch.service, 50) || !text(batch.instance, 100)) throw new Error('Invalid envelope');
  for (const [key, limit] of [['metrics', 100], ['spans', 50], ['logs', 25]]) if (!Array.isArray(batch[key]) || batch[key].length > limit) throw new Error('Invalid batch size');
  const validTime = at => number(at) && at >= now - 3600000 && at <= now + 60000;
  for (const m of batch.metrics) {
    if (!validTime(m.at) || !text(m.kind, 30) || !text(m.name) || !text(m.channel, 80) || !text(m.outcome, 30)
      || !Number.isSafeInteger(m.count) || m.count < 1 || m.count > 1e8 || !number(m.sum) || !number(m.max)
      || !Array.isArray(m.histogram) || m.histogram.length !== BOUNDS.length || !m.histogram.every(x => Number.isSafeInteger(x) && x >= 0)
      || m.histogram.reduce((a, b) => a + b, 0) !== m.count) throw new Error('Invalid metric');
  }
  for (const s of batch.spans) if (!validTime(s.at) || !number(s.duration) || !/^[a-f0-9]{32}$/.test(s.traceId || '')
    || !/^[a-f0-9]{16}$/.test(s.spanId || '') || !(s.parentId === null || /^[a-f0-9]{16}$/.test(s.parentId || ''))
    || !text(s.channel, 80) || !text(s.kind, 30) || !text(s.name) || !text(s.outcome, 30)) throw new Error('Invalid span');
  for (const l of batch.logs) if (!validTime(l.at) || !['warn', 'error', 'fatal'].includes(l.level) || !text(l.name)
    || !text(l.channel, 80) || !(l.traceId === null || /^[a-f0-9]{32}$/.test(l.traceId || ''))
    || !l.fields || typeof l.fields !== 'object' || JSON.stringify(l.fields).length > 2000) throw new Error('Invalid log');
  return batch;
}
export function percentile(histogram, fraction) {
  const total = histogram.reduce((a, b) => a + Number(b), 0);
  if (!total) return null;
  let count = 0;
  for (let i = 0; i < BOUNDS.length; i++) { count += Number(histogram[i]); if (count >= total * fraction) return BOUNDS[i] === 1e12 ? null : BOUNDS[i]; }
  return null;
}
export function summarize(rows) {
  const result = { count: 0, sum: 0, max: 0, errors: 0, histogram: BOUNDS.map(() => 0) };
  for (const row of rows) {
    result.count += Number(row.count); result.sum += Number(row.sum); result.max = Math.max(result.max, Number(row.max));
    if (['error', 'aborted', 'failed'].includes(row.outcome)) result.errors += Number(row.count);
    row.histogram.forEach((v, i) => { result.histogram[i] += Number(v); });
  }
  return { ...result, average: result.count ? result.sum / result.count : null, p50: percentile(result.histogram, .5), p95: percentile(result.histogram, .95), p99: percentile(result.histogram, .99) };
}
export function makePool(url) {
  const pool = new pg.Pool({ connectionString: url, max: 5, connectionTimeoutMillis: 3000, idleTimeoutMillis: 30000, statement_timeout: 8000 });
  pool.on('error', () => console.error('Analytics PostgreSQL connection unavailable'));
  return pool;
}

export async function migrate(pool) {
  await pool.query(`
    CREATE TABLE IF NOT EXISTS analytics_batches (id uuid PRIMARY KEY, received_at timestamptz NOT NULL DEFAULT now());
    CREATE TABLE IF NOT EXISTS analytics_metrics (
      resolution integer NOT NULL, at timestamptz NOT NULL, service text NOT NULL, kind text NOT NULL,
      name text NOT NULL, channel text NOT NULL, outcome text NOT NULL,
      count bigint NOT NULL, sum double precision NOT NULL, max double precision NOT NULL, histogram bigint[] NOT NULL,
      PRIMARY KEY (resolution, at, service, kind, name, channel, outcome)
    ) PARTITION BY RANGE (at);
    ALTER TABLE analytics_metrics ADD COLUMN IF NOT EXISTS sample_at timestamptz,
      ADD COLUMN IF NOT EXISTS sample_value double precision;
    CREATE TABLE IF NOT EXISTS analytics_spans (
      at timestamptz NOT NULL, trace_id text NOT NULL, span_id text NOT NULL, parent_id text,
      service text NOT NULL, channel text NOT NULL, kind text NOT NULL, name text NOT NULL,
      outcome text NOT NULL, duration double precision NOT NULL, partial boolean NOT NULL,
      PRIMARY KEY(at, span_id)
    ) PARTITION BY RANGE (at);
    CREATE INDEX IF NOT EXISTS analytics_spans_lookup ON analytics_spans(trace_id, at);
    CREATE INDEX IF NOT EXISTS analytics_spans_scope ON analytics_spans(channel, at);
    CREATE TABLE IF NOT EXISTS analytics_logs (
      at timestamptz NOT NULL, service text NOT NULL, channel text NOT NULL, level text NOT NULL,
      name text NOT NULL, trace_id text, fields jsonb NOT NULL
    ) PARTITION BY RANGE (at);
    CREATE INDEX IF NOT EXISTS analytics_logs_scope ON analytics_logs(channel, at);
    CREATE TABLE IF NOT EXISTS analytics_resources (
      at timestamptz NOT NULL, service text NOT NULL, name text NOT NULL, value double precision NOT NULL,
      PRIMARY KEY(at, service, name)
    ) PARTITION BY RANGE (at);
    CREATE TABLE IF NOT EXISTS analytics_grants (
      user_id text PRIMARY KEY, role text NOT NULL CHECK(role IN ('viewer','investigator')),
      channels text[] NOT NULL DEFAULT '{}', services text[] NOT NULL DEFAULT '{}',
      expires_at timestamptz, granted_by text NOT NULL, updated_at timestamptz NOT NULL DEFAULT now()
    );
    CREATE TABLE IF NOT EXISTS analytics_audit (
      at timestamptz NOT NULL DEFAULT now(), actor text NOT NULL, action text NOT NULL, subject text NOT NULL
    );
  `);
  await partitions(pool);
}
export async function partitions(pool, now = Date.now()) {
  await ensureMetricDays(pool, now);
  // Identifiers and dates are generated locally, never supplied through the API.
  for (let offset = -1; offset <= 2; offset++) {
    const date = new Date(now + offset * 86400000).toISOString().slice(0, 10);
    const tomorrow = new Date(Date.parse(date) + 86400000).toISOString().slice(0, 10);
    const suffix = date.replaceAll('-', '');
    for (const table of ['spans', 'logs', 'resources']) await pool.query(`CREATE TABLE IF NOT EXISTS analytics_${table}_${suffix} PARTITION OF analytics_${table} FOR VALUES FROM ('${date}') TO ('${tomorrow}')`);
  }
}
export async function retain(pool) {
  await partitions(pool);
  await pool.query("DELETE FROM analytics_batches WHERE received_at < now() - interval '2 days'");
  const children = await pool.query("SELECT relname FROM pg_class WHERE relname ~ '^analytics_(spans|logs|resources)_[0-9]{8}$'");
  for (const { relname } of children.rows) {
    const [, table, day] = /^analytics_(spans|logs|resources)_(\d{8})$/.exec(relname);
    const expiry = Date.parse(`${day.slice(0, 4)}-${day.slice(4, 6)}-${day.slice(6, 8)}`) + 86400000;
    const days = { spans: 3, logs: 7, resources: 30 }[table];
    if (expiry < Date.now() - days * 86400000) await pool.query(`DROP TABLE ${relname}`);
  }
  await pool.query("DELETE FROM analytics_audit WHERE at < now()-interval '365 days'");
  await expireMetrics(pool);
  // A deployment-day leaf can still receive late observations. Convert one
  // closed day per pass so normal retention also finishes the transition.
  const day = (await pendingDays(pool))[0];
  if (day && day < new Date(Date.now()-3600000).toISOString().slice(0,10).replaceAll('-',''))
    await compactDay(pool, day);
}

// Use the same rule for ingestion and short overview reads. Legacy minutes
// already contain their ten-second rows, including on the day of the switch.
const MINUTE_ONLY = `((kind='runtime' AND service='cron')
  OR (kind IN ('worker','queue_run') AND outcome='idle')
  OR (kind IN ('database','db','cache') AND outcome='ok'))`;
const NO_HISTOGRAM = `kind='runtime' AND right(name,3)<>'_ms'`;
const HISTOGRAM_SUM = `CASE WHEN ${NO_HISTOGRAM} THEN '{}'::bigint[]
  ELSE ARRAY[${BOUNDS.map((_, i) => `sum(histogram[${i + 1}])`).join(',')}]::bigint[] END`;

export async function ingest(pool, batch) {
  validateBatch(batch);
  const db = await pool.connect();
  try {
    await db.query('BEGIN');
    const receipt = await db.query('INSERT INTO analytics_batches(id) VALUES($1) ON CONFLICT DO NOTHING RETURNING id', [batch.id]);
    if (!receipt.rowCount) { await db.query('ROLLBACK'); return false; }
    // A JSON recordset avoids a query per observation and keeps ingestion bounded.
    if (batch.metrics.length) await db.query(`
      WITH observations AS (
        SELECT $2::text AS service, m.*
        FROM jsonb_to_recordset($1::jsonb) AS m(at double precision, kind text, name text, channel text, outcome text,
          count bigint, sum double precision, max double precision, histogram bigint[])
      ), buckets AS (
        SELECT m.*, resolution,
          CASE WHEN resolution=10 AND kind='runtime' AND service IN ('api','bot') THEN 30 ELSE resolution END AS width
        FROM observations m CROSS JOIN (VALUES (10),(60),(3600),(86400)) AS r(resolution)
        WHERE resolution<>10 OR NOT ${MINUTE_ONLY}
      )
      INSERT INTO analytics_metrics AS existing
        (resolution,at,service,kind,name,channel,outcome,count,sum,max,histogram,sample_at,sample_value)
      SELECT resolution, to_timestamp(floor(at / 1000 / width) * width), service, kind, name, channel, outcome,
             sum(count), sum(sum), max(max), ${HISTOGRAM_SUM},
             to_timestamp(max(at)/1000), (array_agg(sum/count ORDER BY at DESC))[1]
      FROM buckets
      GROUP BY 1,2,3,4,5,6,7
      ON CONFLICT (resolution, at, service, kind, name, channel, outcome) DO UPDATE SET
        count=existing.count+excluded.count, sum=existing.sum+excluded.sum, max=greatest(existing.max,excluded.max),
        histogram=CASE WHEN cardinality(excluded.histogram)=0 THEN excluded.histogram
          ELSE ARRAY[${BOUNDS.map((_, i) => `existing.histogram[${i + 1}]+excluded.histogram[${i + 1}]`).join(',')}] END,
        sample_at=greatest(existing.sample_at,excluded.sample_at),
        sample_value=CASE WHEN existing.sample_at>excluded.sample_at THEN existing.sample_value ELSE excluded.sample_value END
    `, [JSON.stringify(batch.metrics), batch.service]);
    if (batch.spans.length) await db.query(`INSERT INTO analytics_spans SELECT to_timestamp(at/1000), "traceId", "spanId", "parentId", $2, channel, kind, name, outcome, duration, partial
      FROM jsonb_to_recordset($1::jsonb) AS s(at double precision,"traceId" text,"spanId" text,"parentId" text,channel text,kind text,name text,outcome text,duration double precision,partial boolean)
      ON CONFLICT DO NOTHING`, [JSON.stringify(batch.spans), batch.service]);
    if (batch.logs.length) await db.query(`INSERT INTO analytics_logs SELECT to_timestamp(at/1000),$2,channel,level,name,"traceId",fields
      FROM jsonb_to_recordset($1::jsonb) AS l(at double precision,channel text,level text,name text,"traceId" text,fields jsonb)`, [JSON.stringify(batch.logs), batch.service]);
    await db.query('COMMIT'); return true;
  } catch (error) { await db.query('ROLLBACK'); throw error; }
  finally { db.release(); }
}

export function rangeQuery(query) {
  const minutes = Number(query.minutes || 60);
  if (![15, 60, 360, 1440, 10080, 43200, 525600].includes(minutes)) throw Object.assign(new Error('Unsupported time range'), { status: 400 });
  return { minutes, resolution: minutes <= 60 ? 10 : minutes <= 1440 ? 60 : minutes <= 43200 ? 3600 : 86400 };
}
export function scopeSql(grant, params, filters = {}) {
  const parts = [];
  const add = (sql, value) => { params.push(value); parts.push(sql.replace('?', `$${params.length}`)); };
  // Empty arrays mean global only for grants deliberately created by the owner.
  if (grant.channels.length) add('channel = ANY(?::text[])', grant.channels);
  if (grant.services.length) add('service = ANY(?::text[])', grant.services);
  if (filters.channel) add('channel = ?', String(filters.channel).slice(0, 80));
  if (filters.service) add('service = ?', String(filters.service).slice(0, 50));
  if (filters.kind) add('kind = ?', String(filters.kind).slice(0, 30));
  return parts.length ? ' AND ' + parts.join(' AND ') : '';
}

export async function overview(pool, grant, query) {
  const { minutes, resolution } = rangeQuery(query);
  const now = Date.now(), since = new Date(now - minutes * 60000), step = Math.max(60, resolution);
  const params = [resolution, since];
  let buckets = 'resolution=$1 AND at>=$2';
  if (resolution === 10) {
    // Include a compact bucket crossing the left edge only if its latest sample
    // is in range. Pick one tier per outcome even when both exist in history.
    buckets = `at>=$2::timestamptz-interval '60 seconds' AND coalesce(sample_at,at)>=$2
      AND ((resolution=$1 AND NOT ${MINUTE_ONLY}) OR (resolution=60 AND ${MINUTE_ONLY}))`;
  } else if (resolution === 86400) {
    // A legacy leaf can contain a partial deployment-day rollup. Use its
    // complete hourly rows until compaction replaces the whole UTC day.
    const days = await pendingDays(pool);
    if (days.length) {
      params.push(days);
      const legacy = `(at AT TIME ZONE 'UTC')::date=ANY($3::date[])`;
      buckets = `at>=$2 AND ((resolution=$1 AND NOT (${legacy})) OR
        (resolution=3600 AND at>=($3::date[])[1]::timestamp AT TIME ZONE 'UTC' AND ${legacy}))`;
    }
  }
  const scope = scopeSql(grant, params, query);
  // Aggregate in PostgreSQL: one row per series and outcome, so totals are complete for every range.
  // PostgreSQL compares arrays lexicographically. Keep one [time,value] pair
  // per group instead of sorting and materializing its entire sample history.
  const totalsQuery = pool.query(`SELECT service,kind,name,channel,outcome,sum(count) AS count,sum(sum) AS sum,max(max) AS max,${HISTOGRAM_SUM} AS histogram,
      max(coalesce(sample_at,at)) AS last_at,
      (max(ARRAY[extract(epoch FROM coalesce(sample_at,at))::double precision,coalesce(sample_value,sum/count)]))[2] AS last_value,
      max(at) FILTER (WHERE sample_at IS NULL) AS legacy_at
    FROM analytics_metrics WHERE ${buckets}${scope} GROUP BY service,kind,name,channel,outcome`, params);
  // HTTP and chat always have ten-second rows, so skip the minute partitions.
  const timelineBuckets = resolution === 10 ? `resolution=$1 AND ${buckets}` : buckets;
  const timelineQuery = pool.query(`SELECT floor(extract(epoch FROM at)/${step})*${step}*1000 AS at,kind,sum(count) AS count
    FROM analytics_metrics WHERE ${timelineBuckets} AND kind IN ('http','chat')${scope} GROUP BY 1,2`, params);
  const [totalRows, timeRows] = (await Promise.all([totalsQuery, timelineQuery])).map(result => result.rows);
  const grouped = new Map(), latest = new Map(), times = new Map();
  // Only legacy rollups need a separate lookup to recover a finer reading.
  const lookback = resolution === 10 ? minutes * 60000 : resolution >= 3600 ? 86400000 : 900000;
  if (totalRows.some(row => row.legacy_at && row.legacy_at >= now - lookback - resolution * 1000)) {
    const recentParams = [resolution === 10 ? since : new Date(now - 900000)];
    let fine = '(resolution=10 AND at>=$1)';
    if (resolution >= 3600) { recentParams.push(new Date(now - lookback)); fine += ' OR (resolution=60 AND at>=$2)'; }
    const recentScope = scopeSql(grant, recentParams, query);
    const recent = await pool.query(`SELECT DISTINCT ON (service,kind,name,channel)
        service,kind,name,channel,coalesce(sample_at,at) AS at,coalesce(sample_value,sum/count) AS value
      FROM analytics_metrics WHERE (${fine})${recentScope}
      ORDER BY service,kind,name,channel,coalesce(sample_at,at) DESC,resolution`, recentParams);
    for (const row of recent.rows) latest.set(JSON.stringify([row.service, row.kind, row.name, row.channel]), row);
  }
  for (const row of totalRows) {
    const key = JSON.stringify([row.service, row.kind, row.name, row.channel]);
    if (!grouped.has(key)) grouped.set(key, []);
    grouped.get(key).push(row);
  }
  for (const row of timeRows) {
    const at = Number(row.at), current = times.get(at) || { at, http: 0, chat: 0 };
    current[row.kind] += Number(row.count); times.set(at, current);
  }
  const groups = [...grouped].map(([key, items]) => {
    let last = items.reduce((a, b) => b.last_at > a.last_at ? b : a);
    last = { at: last.last_at, value: Number(last.last_value) };
    const recentRow = latest.get(key);
    if (recentRow && recentRow.at >= last.at) last = { at: recentRow.at, value: Number(recentRow.value) };
    return { service: items[0].service, kind: items[0].kind, name: items[0].name, channel: items[0].channel, ...summarize(items), lastAt: last.at, lastValue: last.value };
  });
  const http = summarize(totalRows.filter(r => r.kind === 'http'));
  const chat = summarize(totalRows.filter(r => r.kind === 'chat'));
  const lastAt = groups.reduce((a, g) => !a || g.lastAt > a ? g.lastAt : a, null);
  const timeline = [...times.values()].sort((a,b)=>a.at-b.at).map(t=>({...t, httpRps:t.http/step, chatRps:t.chat/step}));
  return { minutes, resolution, generatedAt: new Date(now).toISOString(), lastAt, http, chat,
    timeline, groups: groups.sort((a,b)=>b.count-a.count), measured: 'completed operations; latency percentiles are histogram upper bounds; missing buckets are not zero' };
}
