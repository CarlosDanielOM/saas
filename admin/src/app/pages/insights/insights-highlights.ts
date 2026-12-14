import type { InsightsReport, Rate, Retention } from '../../services/growth-api.service';
import { formatNumber, plural } from '../../shared/format';
import { formatSeconds, moduleLabel, rate as pct } from '../growth/growth-model';
import { type CohortGroup, type DayKey, DAY_LABELS, MIN_SAMPLE, STAGES, cohortLabel, enough, isBucket, ofText, share } from './insights-model';

/**
 * Highlights the page writes from the insights report itself (no extra API). Rules from the 4.5 contract:
 * - only rates with at least MIN_SAMPLE mature eligible creators; a comparison needs that on both sides;
 * - every highlight shows its sample sizes and the period it describes;
 * - wording describes what was observed, never cause and effect;
 * - each links to the part of the page that holds the evidence.
 */
export interface Highlight {
  kind: string;
  tone: 'warn' | 'good' | 'info';
  title: string;
  detail: string;
  /** Sample sizes and reference period, always shown. */
  sample: string;
  /** Element id of the evidence. */
  target: string;
  /** Retention grouping to show with the evidence. */
  cohort?: CohortGroup;
}

const CHECKPOINTS: DayKey[] = ['d7', 'd1'];
const ORDER = ['funnel-gap', 'week-change', 'never-used', 'abandoned', 'churn-balance', 'first-module', 'breadth', 'plan', 'paid', 'weekly-kept', 'activation-speed', 'journey'];
const TONE = { warn: 0, good: 1, info: 2 } as const;
const dayWord = (key: DayKey) => DAY_LABELS[key].toLowerCase();

/** Highest and lowest group at the longest checkpoint where at least two groups are large enough. */
function spread(rows: Retention[], group: CohortGroup) {
  for (const day of CHECKPOINTS) {
    const ready = rows.filter((row) => !isBucket(row.key, group) && enough(row[day])).sort((a, b) => b[day].rate! - a[day].rate!);
    if (ready.length >= 2 && ready[0][day].rate! > ready[ready.length - 1][day].rate!) {
      const [top, low] = [ready[0], ready[ready.length - 1]];
      return { day, top, low, topName: cohortLabel(group, top.key), lowName: cohortLabel(group, low.key), groups: ready.length };
    }
  }
  return null;
}

const line = (value: Rate) => `${pct(value.rate)} (${ofText(value)})`;

export function buildHighlights(r: InsightsReport, period: string): Highlight[] {
  const out: Highlight[] = [];
  const cohort = `signups in the ${period}`;
  const stages = new Map(r.stages.map((s) => [s.stage, s]));

  // 1. The weakest 7-day step after signup.
  const steps = (['authorization', 'configuration', 'activation', 'repeat'] as const)
    .map((key) => stages.get(key))
    .filter((s) => !!s && enough(s.d7))
    .sort((a, b) => a!.d7.rate! - b!.d7.rate!);
  if (steps.length) {
    const s = steps[0]!;
    const info = STAGES[s.stage];
    out.push({
      kind: 'funnel-gap',
      tone: steps.length > 1 ? 'warn' : 'info',
      title: `${s.d7.rate! < 0.5 ? 'Only ' : ''}${pct(s.d7.rate)} of ${info.subject} ${info.verb} within 7 days`,
      detail: steps.length > 1 ? `The lowest 7-day step of the ${steps.length} with enough data.` : 'The only step with enough data so far.',
      sample: `${ofText(s.d7)} ${info.base} old enough to measure · ${cohort}`,
      target: `ins-stage-${s.stage}`,
    });
  }

  // 2. Week over week, at the longest checkpoint the two latest large-enough weeks share.
  const weeks = [...r.weeks].sort((a, b) => a.key.localeCompare(b.key));
  for (const day of CHECKPOINTS) {
    const ready = weeks.filter((w) => enough(w[day]));
    if (ready.length < 2) continue;
    const [prev, last] = ready.slice(-2);
    const diff = (last[day].rate! - prev[day].rate!) * 100;
    const verb = Math.abs(diff) < 1 ? 'held steady' : diff > 0 ? 'rose' : 'fell';
    const apart = (Date.parse(last.key) - Date.parse(prev.key)) / 86_400_000;
    const when = apart === 7 ? 'week over week' : 'between the two latest weeks with enough data';
    const filling = last[day].eligible < last.creators ? ` The newer week is still filling in: ${formatNumber(last[day].eligible)} of ${formatNumber(last.creators)} creators have reached ${dayWord(day)}.` : '';
    out.push({
      kind: 'week-change',
      tone: verb === 'rose' ? 'good' : verb === 'fell' ? 'warn' : 'info',
      title: verb === 'held steady' ? `${DAY_LABELS[day]} return held steady at ${pct(last[day].rate)} ${when}` : `${DAY_LABELS[day]} return ${verb} from ${pct(prev[day].rate)} to ${pct(last[day].rate)} ${when}`,
      detail: `${cohortLabel('weeks', prev.key)}: ${ofText(prev[day])}. ${cohortLabel('weeks', last.key)}: ${ofText(last[day])}.${filling}`,
      sample: `${formatNumber(prev[day].eligible)} and ${formatNumber(last[day].eligible)} creators · signup weeks, UTC`,
      target: 'ins-retention',
      cohort: 'weeks',
    });
    break;
  }

  // 3. Set up but never ran.
  const unused = r.features.filter((f) => f.configured >= MIN_SAMPLE && f.never_used > 0).sort((a, b) => b.never_used / b.configured - a.never_used / a.configured)[0];
  if (unused) {
    out.push({
      kind: 'never-used',
      tone: 'warn',
      title: `${formatNumber(unused.never_used)} of ${formatNumber(unused.configured)} creators who set up ${moduleLabel(unused.module)} never ran it`,
      detail: `${share(unused.never_used, unused.configured)} saved it but no matching use followed on the same channel.`,
      sample: `${plural(unused.configured, 'creator')} who set it up · ${cohort}`,
      target: `ins-feature-${unused.module}`,
    });
  }

  // 4. Tried once, no use on a later UTC date within 7 days. A 0% drop-off is not a warning.
  const dropped = r.features.filter((f) => enough(f.abandoned) && f.abandoned.converted > 0 && f.abandoned.rate > 0).sort((a, b) => b.abandoned.rate! - a.abandoned.rate!)[0];
  if (dropped) {
    out.push({
      kind: 'abandoned',
      tone: 'warn',
      title: `${pct(dropped.abandoned.rate)} of creators who tried ${moduleLabel(dropped.module)} didn't use it again on a later day within 7 days`,
      detail: 'The highest drop-off among modules with enough data: no further use on a later UTC date within 7 days of the first.',
      sample: `${ofText(dropped.abandoned)} creators whose first use is at least 7 days before the report end · ${cohort}`,
      target: `ins-feature-${dropped.module}`,
    });
  }

  // 5. Stopped vs came back (all creators, rolling 30 days).
  const a = r.activity;
  if (a.monthly.eligible >= MIN_SAMPLE && a.inactive !== a.reactivated) {
    const more = a.inactive > a.reactivated;
    out.push({
      kind: 'churn-balance',
      tone: more ? 'warn' : 'good',
      title: more ? `More creators stopped than came back: ${formatNumber(a.inactive)} vs ${formatNumber(a.reactivated)}` : `More creators came back than stopped: ${formatNumber(a.reactivated)} vs ${formatNumber(a.inactive)}`,
      detail: 'Stopped: active in the 30 days before, not since. Came back: active now after 30 days with no activity, active before that. Active: a module use or a live stream seen with the bot on.',
      sample: `${plural(a.monthly.eligible, 'creator')} active in the 30 days before · last 30 days vs the 30 before`,
      target: 'ins-activity',
    });
  }

  // 6–8. Group comparisons (both sides at least MIN_SAMPLE).
  const comparisons: Array<[string, CohortGroup, Retention[], (s: NonNullable<ReturnType<typeof spread>>) => string]> = [
    ['first-module', 'first_modules', r.first_modules, (s) => `Creators who started with ${s.topName} came back on ${dayWord(s.day)} most often`],
    ['breadth', 'breadth', r.breadth, (s) => `${DAY_LABELS[s.day]} return was highest for creators with ${s.topName.toLowerCase()} on day 1`],
    ['plan', 'plans', r.plans, (s) => `${DAY_LABELS[s.day]} return was highest on ${s.topName}`],
  ];
  for (const [kind, group, rows, title] of comparisons) {
    const s = spread(rows, group);
    if (!s) continue;
    out.push({
      kind,
      tone: 'info',
      title: title(s),
      detail: `${s.topName}: ${line(s.top[s.day])}. ${s.lowName}: ${line(s.low[s.day])}. Seen together, not proof that one causes the other.`,
      sample: `${s.groups} groups with ${MIN_SAMPLE}+ creators · ${cohort} at least 24 hours old`,
      target: 'ins-retention',
      cohort: group,
    });
  }

  // 9. Paid within 7 days of first use.
  const paid = r.features.filter((f) => enough(f.paid) && f.paid.converted > 0).sort((x, y) => y.paid.rate! - x.paid.rate!)[0];
  if (paid) {
    out.push({
      kind: 'paid',
      tone: 'good',
      title: `${pct(paid.paid.rate)} of creators paid within 7 days of first using ${moduleLabel(paid.module)}`,
      detail: 'First observed subscription payment, among creators with no earlier one. Observed, not caused by the module.',
      sample: `${ofText(paid.paid)} creators whose first use is at least 7 days before the report end · ${cohort}`,
      target: `ins-feature-${paid.module}`,
    });
  }

  // 10. Week-to-week activity (all creators).
  if (enough(a.weekly)) {
    out.push({
      kind: 'weekly-kept',
      tone: 'info',
      title: `${pct(a.weekly.rate)} of last week's active creators were active again this week`,
      detail: enough(a.monthly) ? `Month to month: ${pct(a.monthly.rate)} (${ofText(a.monthly)}).` : 'Month-to-month needs more creators.',
      sample: `${ofText(a.weekly)} creators · last 7 days vs the 7 before`,
      target: 'ins-activity',
    });
  }

  // 11. How fast new creators reach a first use.
  const act = stages.get('activation');
  if (act && act.completed >= MIN_SAMPLE && act.median_seconds !== null) {
    out.push({
      kind: 'activation-speed',
      tone: 'info',
      title: `Half of activated creators used a module within ${formatSeconds(act.median_seconds)} of signing up`,
      detail: act.p90_seconds !== null ? `9 in 10 did within ${formatSeconds(act.p90_seconds)}.` : '',
      sample: `${plural(act.completed, 'creator')} who used a module · ${cohort}`,
      target: 'ins-stage-activation',
    });
  }

  // 12. The most common second step.
  const total = r.journeys.reduce((sum, j) => sum + j.creators, 0);
  const top = [...r.journeys].sort((x, y) => y.creators - x.creators)[0];
  if (top && total >= MIN_SAMPLE) {
    out.push({
      kind: 'journey',
      tone: 'info',
      title: `Most common next step: ${moduleLabel(top.first)} → ${moduleLabel(top.second)}`,
      detail: `${share(top.creators, total)} of creators who tried a second module took this path.`,
      sample: `${formatNumber(top.creators)} of ${formatNumber(total)} creators · ${cohort}`,
      target: 'ins-journeys',
    });
  }

  return out.sort((x, y) => TONE[x.tone] - TONE[y.tone] || ORDER.indexOf(x.kind) - ORDER.indexOf(y.kind));
}
