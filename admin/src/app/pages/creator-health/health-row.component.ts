import { ChangeDetectionStrategy, Component, computed, input, output } from '@angular/core';
import { RouterLink } from '@angular/router';

import { AvatarComponent } from '../../shared/avatar/avatar.component';
import { dateTime, formatNumber, plural, relativeTime } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { PLATFORM_LABEL } from '../engagement/engagement-model';
import { moduleLabel, rate } from '../growth/growth-model';
import { daysParams, timelineLink } from './creator-health-links';
import {
  type Compare,
  FIRST_TEXT,
  HEALTH_FLOOR_LABEL,
  type HealthView,
  LOOKBACK_DAYS,
  PLAN_LABEL,
  type PeriodView,
  SITUATION,
  compareStart,
  moduleList,
  streamsLine,
} from './creator-health-model';

type MetricKey = 'streams' | 'used' | 'quiet_enabled' | 'disabled' | 'unknown' | 'uses';
const METRICS: Array<{ key: MetricKey; label: string }> = [
  { key: 'streams', label: 'Streams' },
  { key: 'used', label: 'Used Dima' },
  { key: 'quiet_enabled', label: 'Bot on, no use' },
  { key: 'disabled', label: 'Bot off' },
  { key: 'unknown', label: 'Status unclear' },
  { key: 'uses', label: 'Uses during streams' },
];

/**
 * One creator on Creator health: a dense row (name, plan, the main sign, last activity) that opens in place into why
 * it's listed, the setup and first stream, streams now and before, features used live, and payments with the 14 days
 * before them. The Timeline link is first: that's where the owner investigates. Only an open Twitch row looks up its
 * picture, so a long list never fires one request per row.
 */
@Component({
  selector: 'app-health-row',
  templateUrl: './health-row.component.html',
  styleUrl: './health-row.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, IconComponent, AvatarComponent],
})
export class HealthRowComponent {
  readonly row = input.required<HealthView>();
  readonly expanded = input(false);
  readonly compare = input<Compare>('none');
  readonly days = input(30);
  readonly toggle = output<void>();

  readonly num = formatNumber;
  readonly when = dateTime;
  readonly metrics = METRICS;
  readonly planLabel = PLAN_LABEL;
  readonly floorLabel = HEALTH_FLOOR_LABEL;
  readonly lookback = LOOKBACK_DAYS;
  readonly label = moduleLabel;

  readonly id = computed(() => `hr-${this.row().key.replace(':', '-')}`);
  readonly situation = computed(() => SITUATION[this.row().situation]);
  readonly periodTitle = computed(() => (this.days() === 365 ? 'Last year' : `Last ${this.days()} days`));
  readonly beforeTitle = computed(() => (this.days() === 365 ? 'Year before' : `${this.days()} days before`));
  readonly before = computed(() => (this.days() === 365 ? 'the year before' : `the ${this.days()} days before`));
  readonly daysParam = computed(() => daysParams(this.days()));
  readonly timeline = computed(() => timelineLink(this.row().platform, this.row().channelID));
  readonly startDay = computed(() => compareStart(this.days()));
  /** The channel workspace exists for Twitch accounts only. */
  readonly workspace = computed(() => this.row().accounts.find((a) => a.platform === 'twitch') ?? null);
  readonly setupLabel = computed(() => (this.row().setup_module ? moduleLabel(this.row().setup_module!) : 'a feature'));

  readonly last = computed(() => {
    const at = this.row().last_active_at;
    return at
      ? { short: relativeTime(at), long: `Last active ${dateTime(at)}` }
      : { short: 'Not active', long: 'No feature use or bot-on stream in this period or the one before' };
  });

  /** "Set up Commands · first stream: bot on, nothing used · 3 streams, 1 used Dima" */
  readonly meta = computed(() => {
    const r = this.row();
    const parts: string[] = [];
    if (r.setup_at) {
      const first =
        r.first_stream === 'used' ? (r.setup_used ? 'first stream used it' : 'first stream used another feature') : `first stream: ${FIRST_TEXT[r.first_stream].toLowerCase()}`;
      parts.push(r.first_stream === 'waiting' ? `Set up ${this.setupLabel()}, not live since` : `Set up ${this.setupLabel()} · ${first}`);
    } else if (r.signals.signup) {
      parts.push('Signed up, no setup save seen');
    }
    const now = r.current;
    parts.push(now.streams ? `${plural(now.streams, 'stream')}, ${formatNumber(now.used)} used Dima` : 'No stream seen');
    if (r.signals.dropped) parts.push(`${r.lost_modules.map(moduleLabel).join(', ')} unused now`);
    return parts.join(' · ');
  });

  /** Why the row is in "Needs a look", one plain sentence per sign. */
  readonly reasons = computed(() => {
    const r = this.row();
    const s = r.signals;
    const out: Array<{ key: string; text: string }> = [];
    if (s.setupUnused) {
      const setup = `Saved a ${this.setupLabel()} setup ${dateTime(r.setup_at)}`;
      const text =
        r.first_stream === 'quiet_enabled'
          ? `${setup}, then went live with the bot on and nothing was used on the first stream after it.`
          : r.first_stream === 'disabled'
            ? `${setup}, then the first stream after it was seen with the bot off.`
            : `${setup}. The first stream after it used Dima, but not ${this.setupLabel()}.`;
      out.push({ key: 'setup_unused', text });
    }
    if (s.liveNoUse) {
      const now = r.current;
      const mix = [now.quiet_enabled ? `bot on in ${formatNumber(now.quiet_enabled)}` : '', now.disabled ? `bot off in ${formatNumber(now.disabled)}` : '']
        .filter(Boolean)
        .join(', ');
      out.push({
        key: 'live_no_use',
        text: `Went live in this period with no feature use on any stream (${mix}).${now.quiet_enabled ? ' Bot on with no use still counts as active.' : ''}`,
      });
    }
    if (s.signup) out.push({ key: 'signup', text: `Signed up ${dateTime(r.signup_at)}, no setup save seen since, and not active.` });
    if (s.inactive) {
      out.push({
        key: 'inactive',
        text: `Active in ${this.before()}, but no feature use or bot-on stream seen in this period. Silence isn't proof they left.`,
      });
    }
    if (s.dropped) {
      out.push({
        key: 'dropped',
        text: `Used ${r.lost_modules.map(moduleLabel).join(', ')} on 2 or more streams before, and on none of ${formatNumber(r.current.known)} streams with a known status now.`,
      });
    }
    if (s.declining) {
      out.push({
        key: 'declining',
        text: `Used Dima on ${rate(r.current.share)} of streams with a known status now (${formatNumber(r.current.known)}), down from ${rate(r.previous.share)} (${formatNumber(r.previous.known)}).`,
      });
    }
    return out;
  });

  readonly setupText = computed(() => {
    const r = this.row();
    return r.setup_at ? `${this.setupLabel()} · ${dateTime(r.setup_at)}` : 'No setup save seen in this period';
  });

  readonly firstText = computed(() => {
    const r = this.row();
    const state = r.first_stream === 'used' ? (r.setup_used ? `Used ${this.setupLabel()}` : `Used Dima, not ${this.setupLabel()}`) : FIRST_TEXT[r.first_stream];
    return { state, at: r.first_stream_at ? dateTime(r.first_stream_at) : null };
  });

  readonly shareText = computed(() => {
    const r = this.row();
    const line = (p: PeriodView) => (p.known ? `${rate(p.share)} of ${plural(p.known, 'stream')} with a known status` : 'no stream with a known status');
    const now = `Used Dima on ${line(r.current)} in this period`;
    return this.compare() === 'full' ? `${now}; ${line(r.previous)} before.` : `${now}.`;
  });

  readonly modulesNow = computed(() => moduleList(this.row().current.modules, 6));

  readonly befores = computed(() => {
    const r = this.row();
    const out: Array<{ key: 'paid' | 'cancel'; title: string; line: string; partial: boolean }> = [];
    const line = (p: PeriodView | null) => {
      if (!p) return 'Not available.';
      const parts = [streamsLine(p)];
      parts.push(p.uses ? `${plural(p.uses, 'use')} during streams` : 'no use during streams');
      const mods = moduleList(p.modules);
      if (mods) parts.push(mods);
      parts.push(p.active ? 'active' : 'not active');
      return parts.join(' · ');
    };
    if (r.paid_at) out.push({ key: 'paid', title: `${LOOKBACK_DAYS} days before paying`, line: line(r.before_paid), partial: r.paidLookbackPartial });
    if (r.cancel_at) {
      out.push({
        key: 'cancel',
        title: `${LOOKBACK_DAYS} days before ${r.cancel_status === 'ended' ? 'it ended' : 'canceling'}`,
        line: line(r.before_cancel),
        partial: r.cancelLookbackPartial,
      });
    }
    return out;
  });

  readonly linked = computed(() => {
    const accounts = this.row().accounts;
    return accounts.length > 1 ? accounts.map((a) => `${a.name} (${PLATFORM_LABEL[a.platform]})`).join(', ') : '';
  });
}
