import { HttpErrorResponse } from '@angular/common/http';
import { ChangeDetectionStrategy, Component, DestroyRef, computed, inject, signal } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { ActivatedRoute, Router, RouterLink } from '@angular/router';
import { Subscription, combineLatest } from 'rxjs';

import type { EngagementDays, EngagementPlatform, EngagementReport } from '../../services/growth-api.service';
import { GrowthApiService } from '../../services/growth-api.service';
import { clockTime, formatNumber, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { ReportTabsComponent } from '../../shared/report-tabs/report-tabs.component';
import { SkeletonComponent } from '../../shared/skeleton/skeleton.component';
import { COLLECTION_START_LABEL, windowLabel } from '../growth/growth-model';
import { HEALTH_PATH, daysParams, timelineLink } from '../creator-health/creator-health-links';
import { type CreatorsQuery, creatorsParams } from '../creators/creators-links';
import { AvatarComponent } from '../../shared/avatar/avatar.component';
import {
  DEFAULT_DAYS,
  PERIODS,
  PLATFORM_LABEL,
  collected,
  decimal,
  formatSeconds,
  isChannelID,
  isPlatform,
  parseDays,
  periodText,
  rate,
  readEngagement,
} from './engagement-model';
import { EngDailyComponent } from './eng-daily.component';
import { EngDepthComponent } from './eng-depth.component';
import { EngMeasuresComponent } from './eng-measures.component';
import { EngModulesComponent } from './eng-modules.component';
import { EngPlatformsComponent } from './eng-platforms.component';
import { EngStatusComponent } from './eng-status.component';
import { EngTimeComponent } from './eng-time.component';

/** Why the page has no report to show: the route, the owner check, the broadcaster lookup or the service. */
type Failure = 'invalid' | 'forbidden' | 'missing' | 'failed';

type Scope = { kind: 'all' } | { kind: 'creator'; platform: EngagementPlatform; channelID: string } | { kind: 'invalid' };

const JUMPS = [
  { id: 'eg-status', label: 'Streams' },
  { id: 'eg-daily', label: 'Day by day' },
  { id: 'eg-time', label: 'Time' },
  { id: 'eg-modules', label: 'Modules' },
  { id: 'eg-platforms', label: 'Platforms' },
  { id: 'eg-limits', label: 'Limits' },
] as const;

interface Kpi {
  key: string;
  label: string;
  value: string;
  note: string;
  tone?: 'warn';
  /** The creators behind this number, on the everyone view only. */
  link?: { query: Record<string, string>; id: string; label: string };
}

/**
 * Stream engagement: "Do creators use Dima while they're live?"
 *
 * `/engagement` reads everyone; `/engagement/:platform/:channelID` reads the one creator behind that broadcaster
 * account (the server resolves it and includes every linked account). Both share one design. The period is in the
 * URL as `?days=` (30 stays out of it). The only identity on screen is the routed account the owner opened; no
 * channel name is looked up or assumed for the creator.
 */
@Component({
  selector: 'app-engagement-page',
  templateUrl: './engagement-page.component.html',
  styleUrls: ['./engagement-shared.css', './engagement-page.component.css'],
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [
    RouterLink,
    ReportTabsComponent,
    IconComponent,
    AvatarComponent,
    SkeletonComponent,
    EngStatusComponent,
    EngDailyComponent,
    EngTimeComponent,
    EngDepthComponent,
    EngModulesComponent,
    EngPlatformsComponent,
    EngMeasuresComponent,
  ],
})
export class EngagementPageComponent {
  private readonly api = inject(GrowthApiService);
  private readonly route = inject(ActivatedRoute);
  private readonly router = inject(Router);

  readonly periods = PERIODS;
  readonly jumps = JUMPS;
  readonly startLabel = COLLECTION_START_LABEL;
  readonly num = formatNumber;
  readonly plural = plural;
  readonly rate = rate;
  readonly seconds = formatSeconds;

  readonly scope = signal<Scope>({ kind: 'all' });
  readonly days = signal<EngagementDays>(DEFAULT_DAYS);

  readonly report = signal<EngagementReport | null>(null);
  readonly loading = signal(false);
  readonly failure = signal<Failure | null>(null);
  readonly at = signal<number | null>(null);
  private request?: Subscription;
  /** Which scope the shown report belongs to; a different creator never shows another one's numbers. */
  private shownScope = '';

  constructor() {
    combineLatest([this.route.paramMap, this.route.queryParamMap])
      .pipe(takeUntilDestroyed(inject(DestroyRef)))
      .subscribe(([params, query]) => {
        const platform = params.get('platform');
        const channelID = params.get('channelID');
        const scope: Scope =
          platform === null && channelID === null
            ? { kind: 'all' }
            : isPlatform(platform) && isChannelID(channelID)
              ? { kind: 'creator', platform, channelID }
              : { kind: 'invalid' };
        const days = parseDays(query.get('days'));
        const changed = this.key(scope) !== this.key(this.scope()) || days !== this.days() || (!this.report() && !this.request);
        this.scope.set(scope);
        this.days.set(days);
        if (changed) this.load();
      });
    inject(DestroyRef).onDestroy(() => this.request?.unsubscribe());
  }

  /* ---------- Scope ---------- */

  readonly creator = computed(() => {
    const scope = this.scope();
    return scope.kind === 'creator' ? { ...scope, platformLabel: PLATFORM_LABEL[scope.platform] } : null;
  });
  readonly scopeName = computed(() => (this.scope().kind === 'all' ? 'all' : 'creator'));
  /** The creator's name when the API resolved it for the shown report; never another creator's (load clears it). */
  readonly creatorName = computed(() => (this.creator() ? (this.report()?.name ?? null) : null));
  /** Drill-downs into the creator list exist on the everyone view only, for the shown period. */
  readonly drillDays = computed<EngagementDays | null>(() => {
    const r = this.report();
    return this.scope().kind === 'all' && r ? parseDays(String(r.window.days)) : null;
  });
  readonly creatorsAll = computed(() => creatorsParams({ days: this.days() }));
  /** Creator health and timelines for the same period: plain links, so the report sends nothing for them. */
  readonly healthPath = HEALTH_PATH;
  readonly healthDays = computed(() => daysParams(this.days()));
  timelineOf(c: { platform: EngagementPlatform; channelID: string }): string[] {
    return timelineLink(c.platform, c.channelID);
  }
  readonly title = computed(() => (this.scope().kind === 'all' ? 'Stream engagement' : 'Creator engagement'));

  /* ---------- Period ---------- */

  readonly shownDays = computed(() => this.report()?.window.days ?? this.days());
  readonly periodChip = computed(() => periodText(this.shownDays()));
  readonly windowText = computed(() => {
    const w = this.report()?.window;
    return w ? windowLabel({ ...w, retention_years: 0 }) : '';
  });
  readonly coverage = computed(() => {
    const w = this.report()?.window;
    return w ? collected(w) : null;
  });
  readonly updated = computed(() => clockTime(this.at()));
  readonly stalePeriod = computed(() => !!this.report() && this.shownDays() !== this.days());

  setDays(days: EngagementDays): void {
    if (days === this.days()) return;
    void this.router.navigate([], {
      relativeTo: this.route,
      queryParams: { days: days === DEFAULT_DAYS ? null : days },
      queryParamsHandling: 'merge',
      replaceUrl: true,
    });
  }

  /* ---------- The answer ---------- */

  readonly empty = computed(() => {
    const r = this.report();
    return !!r && !r.totals.streams && !r.active_creators;
  });

  readonly answer = computed(() => {
    const r = this.report();
    if (!r) return null;
    const t = r.totals;
    const period = periodText(r.window.days).toLowerCase();
    const creator = this.scope().kind === 'creator';
    if (!t.streams && !r.active_creators) {
      return creator
        ? {
            tone: 'plain' as const,
            title: `No eligible observations for this creator in the ${period}`,
            text: "That doesn't mean they didn't stream: analytics may be off for them, or nothing was recorded. Data starts " + COLLECTION_START_LABEL + ' with no older history.',
          }
        : {
            tone: 'plain' as const,
            title: `No streams or active creators in the ${period}`,
            text: 'A stream shows up once Dima sees it live, a module is used in it, or it ends. Missing data isn’t proof nobody streamed.',
          };
    }
    const status = this.activeLine(r, creator);
    if (!t.streams) {
      return {
        tone: 'plain' as const,
        title: creator ? 'Active, but no live stream was observed' : `${plural(r.active_creators, 'active creator')}, but no live stream observed`,
        text: `${status} Module uses outside a stream still count as activity.`,
      };
    }
    const subject = creator ? 'This creator used Dima' : 'Dima was used';
    const rest: string[] = [];
    if (t.quiet_enabled) rest.push(`${formatNumber(t.quiet_enabled)} more had the bot on but no recorded use`);
    if (t.disabled) rest.push(`${formatNumber(t.disabled)} had it off`);
    if (t.unknown) rest.push(`${formatNumber(t.unknown)} ${t.unknown === 1 ? 'has' : 'have'} no clear bot status`);
    const restText = rest.length ? `${rest.join(', ').replace(/, ([^,]*)$/, ' and $1')}.` : '';
    return {
      tone: 'plain' as const,
      title: `${subject} in ${formatNumber(t.used)} of ${plural(t.streams, 'stream')} (${rate(t.use_rate)})`,
      text: [restText, status].filter(Boolean).join(' '),
    };
  });

  /** Who counts as active: a module use (live or offline) or a live stream with the bot on. */
  private activeLine(r: EngagementReport, creator: boolean): string {
    if (creator) {
      if (r.module_creators) return 'Active in this period: they used a module.';
      if (r.enabled_only_creators) return 'Active in this period: seen live with the bot on, with no module use recorded.';
      return 'Not active in this period: no module use and no live stream seen with the bot on.';
    }
    const parts = [`${plural(r.active_creators, 'creator')} active`, `${formatNumber(r.module_creators)} used a module`];
    if (r.enabled_only_creators) parts.push(`${formatNumber(r.enabled_only_creators)} only went live with the bot on`);
    return `${parts[0]}: ${parts.slice(1).join(', ')}.`;
  }

  /* ---------- Numbers at a glance ---------- */

  readonly kpis = computed<Kpi[]>(() => {
    const r = this.report();
    if (!r) return [];
    const t = r.totals;
    const creator = this.scope().kind === 'creator';
    const active: Kpi = creator
      ? {
          key: 'active',
          label: 'Active',
          value: r.module_creators ? 'Yes' : r.enabled_only_creators ? 'Bot on only' : 'No',
          note: r.module_creators ? 'Used a module' : r.enabled_only_creators ? 'Went live with the bot on, no use' : 'No use, no bot-on stream',
        }
      : {
          key: 'active',
          label: 'Active creators',
          value: formatNumber(r.active_creators),
          note: `${formatNumber(r.module_creators)} used a module · ${formatNumber(r.enabled_only_creators)} bot on only`,
        };
    const drill = (query: CreatorsQuery, id: string, label: string, when: boolean) =>
      !creator && when ? { query: creatorsParams({ days: parseDays(String(r.window.days)), ...query }), id, label } : undefined;
    active.link = drill({ filter: 'active' }, 'active', `See the ${plural(r.active_creators, 'active creator')}`, r.active_creators > 0);
    return [
      active,
      {
        key: 'streams',
        label: 'Streams',
        value: formatNumber(t.streams),
        note: `${plural(t.creators, 'creator')} · ${plural(t.channels, 'channel')} · ${formatNumber(t.closed)} ended`,
        link: drill({ filter: 'streamed' }, 'streamed', `See the ${plural(t.creators, 'creator')} seen live`, t.creators > 0),
      },
      {
        key: 'use_rate',
        label: 'Used Dima',
        value: rate(t.use_rate),
        note: t.streams ? `${formatNumber(t.used)} of ${plural(t.streams, 'stream')}` : 'No streams yet',
        link: drill({ filter: 'used_live' }, 'state:used', 'See the creators who used Dima in a stream', t.used > 0),
      },
      {
        key: 'coverage',
        label: 'Used or bot on',
        value: rate(t.coverage),
        note: t.streams ? `${formatNumber(t.used + t.quiet_enabled)} of ${formatNumber(t.streams)} · not uptime` : 'No streams yet',
        tone: t.streams && t.unknown / t.streams >= 0.5 ? 'warn' : undefined,
      },
      {
        key: 'per_hour',
        label: 'Uses per hour',
        value: decimal(t.uses_per_hour),
        note: t.seconds ? `${formatNumber(t.timed_uses)} uses in ${formatSeconds(t.seconds)} ended` : 'No ended stream time',
      },
      { key: 'per_stream', label: 'Uses per stream', value: decimal(t.uses_per_stream), note: t.streams ? `${plural(t.uses, 'use')} in ${plural(t.streams, 'stream')}` : 'No streams yet' },
      {
        key: 'repeat',
        label: 'Next stream used too',
        value: rate(r.repeat.rate),
        note: r.repeat.eligible ? `${formatNumber(r.repeat.returned)} of ${formatNumber(r.repeat.eligible)} next streams` : 'Needs a used stream with a next one',
      },
      {
        key: 'streak',
        label: 'Longest run',
        value: t.longest_streak ? plural(t.longest_streak, 'stream') : '—',
        note: creator ? 'Used streams in a row' : `${plural(t.repeated_creators, 'creator')} used 2+ streams`,
        link: drill({ filter: 'streamed', sort: 'streak' }, 'streak', 'See creators by their longest run', t.longest_streak > 0),
      },
    ];
  });

  /* ---------- Loading ---------- */

  load(): void {
    this.request?.unsubscribe();
    this.request = undefined;
    const scope = this.scope();
    const key = this.key(scope);
    if (key !== this.shownScope || !this.report()) {
      this.shownScope = '';
      this.failure.set(null);
      this.report.set(null);
      this.at.set(null);
    }
    if (scope.kind === 'invalid') {
      this.loading.set(false);
      this.failure.set('invalid');
      return;
    }
    this.loading.set(true);
    const broadcaster = scope.kind === 'creator' ? { platform: scope.platform, channelID: scope.channelID } : undefined;
    this.request = this.api.engagement(this.days(), broadcaster).subscribe({
      next: (response) => {
        const report = response && !response.error ? readEngagement(response.data) : null;
        if (!report) {
          this.fail('failed');
          return;
        }
        this.report.set(report);
        this.shownScope = key;
        this.at.set(Date.now());
        this.failure.set(null);
        this.loading.set(false);
      },
      error: (error: unknown) => {
        const status = error instanceof HttpErrorResponse ? error.status : 0;
        this.fail(status === 403 ? 'forbidden' : status === 404 ? 'missing' : status === 400 ? 'invalid' : 'failed');
      },
    });
  }

  /** Scrolls to a part of the page and moves focus there, so keyboard and screen-reader users land with it. */
  jump(id: string): void {
    const target = document.getElementById(id);
    if (!target) return;
    const reduce = typeof matchMedia === 'function' && matchMedia('(prefers-reduced-motion: reduce)').matches;
    target.scrollIntoView({ behavior: reduce ? 'auto' : 'smooth', block: 'start' });
    target.focus({ preventScroll: true });
  }

  private fail(failure: Failure): void {
    this.failure.set(failure);
    this.loading.set(false);
  }

  private key(scope: Scope): string {
    return scope.kind === 'creator' ? `${scope.platform}/${scope.channelID}` : scope.kind;
  }
}
