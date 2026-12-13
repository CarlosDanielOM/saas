import { setTimeout as delay } from 'node:timers/promises';
import { makePool } from './store.mjs';
import { compactDay, legacyDays } from './metric-partitions.mjs';

const selected = process.argv[2];
if (process.argv.length > 3 || (selected !== undefined && !/^\d{8}$/.test(selected)))
  throw Error('Usage: node src/compact-history.mjs [YYYYMMDD]');
const pool = makePool(process.env.DATABASE_URL);
try {
  const cutoff = new Date(Date.now()-3600000).toISOString().slice(0,10).replaceAll('-','');
  const days = (await legacyDays(pool)).filter(day => day < cutoff);
  if (selected && !days.includes(selected)) throw Error('Expected a closed legacy day');
  for (const day of selected ? [selected] : days) {
    const start = Date.now();
    for (let attempt=0; ; attempt++) {
      try {
        if (await compactDay(pool,day)) {
          console.log('Verified and converted',day,Date.now()-start,'ms');
          break;
        }
        if (!(await legacyDays(pool)).includes(day)) break;
        if (attempt >= 3) throw Error('Compaction already running');
      } catch (error) {
        if (error.code !== '55P03' || attempt >= 3) throw error;
      }
      await delay(1000 * (attempt+1));
    }
  }
} finally { await pool.end(); }
