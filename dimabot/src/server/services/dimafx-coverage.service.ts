import { DimafxPlaybackSchema } from '../../schemas/dimafx_playback.schema.js';

interface UsageRow {
  id: string;
  credits: number;
  /** Set when the logo discount lowered `credits`; the job keeps the price before it. */
  discount?: string | null;
  listCredits?: number | null;
}

/**
 * Join only issued receipts to their original jobs, in a single channel-scoped read.
 * Queued or skipped jobs alone never count as usage. Missing/expired jobs leave the
 * actual net charge intact. Keep revenue estimates and viewer data private.
 */
export async function withDimafxCoverage<T extends UsageRow>(channelID: string, rows: T[]) {
  const prefix = 'dimafx_tts_';
  const ids = rows.filter(row => row.id.startsWith(prefix)).map(row => row.id.slice(prefix.length));
  if (!ids.length) return rows;
  const jobs = await DimafxPlaybackSchema.find({ channelID, _id: { $in: ids } })
    .select('payload.speechCoverage').lean();
  const byEntry = new Map(jobs.map(job => [prefix + job._id, job.payload?.speechCoverage]));
  return rows.map(row => {
    const coverage = byEntry.get(row.id);
    const listed = row.discount ? row.listCredits : row.credits;
    if (!coverage || coverage.coveredCredits <= 0 || coverage.netCredits !== listed) return row;
    const { fundedBits, grossCredits, coveredCredits } = coverage;
    return { ...row, dimafxCoverage: { fundedBits, grossCredits, coveredCredits } };
  });
}
