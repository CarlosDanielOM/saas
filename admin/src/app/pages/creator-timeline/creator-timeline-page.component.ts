import { HttpErrorResponse } from '@angular/common/http';
import { ChangeDetectionStrategy, Component, DestroyRef, computed, inject, signal } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { ActivatedRoute, Router, RouterLink } from '@angular/router';
import { combineLatest } from 'rxjs';
import type { Subscription } from 'rxjs';

import type { EngagementDays, EngagementPlatform } from '../../services/growth-api.service';
import { GrowthApiService } from '../../services/growth-api.service';
import { AvatarComponent } from '../../shared/avatar/avatar.component';
import { clockTime, dateTime, dayLabel, formatNumber, localDayKey, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { ReportTabsComponent } from '../../shared/report-tabs/report-tabs.component';
import { SkeletonComponent } from '../../shared/skeleton/skeleton.component';
import { HEALTH_PATH, daysParams } from '../creator-health/creator-health-links';
import { PERIODS, PLATFORM_LABEL, isChannelID, isPlatform, periodText } from '../engagement/engagement-model';
import { coverage, windowLabel } from '../growth/growth-model';
import {
  type EventView,
  PAGE_SIZE,
  SHOWS,
  type TimelineShow,
  type TimelineState,
  type TimelineView,
  parseState,
  readTimeline,
  stateParams,
} from './creator-timeline-model';

/** Why there's no timeline to show: the address, the owner check, the creator lookup, or the service. */
type Failure = 'invalid' | 'forbidden' | 'missing' | 'failed';
type Scope = { kind: 'creator'; platform: EngagementPlatform; channelID: string } | { kind: 'invalid' };

const STREAM_WORDS: Record<string, string> = {
  used: 'used Dima',
  quiet_enabled: 'bot on, nothing used',
  disabled: 'bot off',
  unknown: 'bot status unclear',
};

/**
 * One creator's timeline: "What happened for this creator, and where might they have hit friction?"
 *
 * `/creator-timeline/:platform/:channelID?days=` reads the creator behind that account, every linked account
 * together, in one request per period. A bad address never makes a request. Lost owner access, a bad address or an
 * unknown creator clears the shown timeline at once; a passing failure keeps it, marked stale, for the same creator
 * only. Filters and paging are local and live in the URL.
 */
@Component({
  selector: 'app-creator-timeline-page',
  templateUrl: './creator-timeline-page.component.html',
  styleUrl: './creator-timeline-page.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, ReportTabsComponent, IconComponent, SkeletonComponent, AvatarComponent],
})
export class CreatorTimelinePageComponent {
  private readonly api = inject(GrowthApiService);
  private readonly route = inject(ActivatedRoute);
  private readonly router = inject(Router);

  readonly periods = PERIODS;
  readonly shows = SHOWS;
  readonly num = formatNumber;
  readonly plural = plural;
  readonly healthPath = HEALTH_PATH;

  readonly scope = signal<Scope>({ kind: 'invalid' });
  readonly state = signal<TimelineState>(parseState(this.route.snapshot.queryParamMap));
  readonly report = signal<TimelineView | null>(null);
  readonly loading = signal(false);
  readonly failure = signal<Failure | null>(null);
  readonly at = signal<number | null>(null);
  private shownScope = '';
  private request?: Subscription;

  constructor() {
    const destroy = inject(DestroyRef);
    combineLatest([this.route.paramMap, this.route.queryParamMap])
      .pipe(takeUntilDestroyed(destroy))
      .subscribe(([params, query]) => {
        const platform = params.get('platform');
        const channelID = params.get('channelID');
        const scope: Scope =
          isPlatform(platform) && isChannelID(channelID) ? { kind: 'creator', platform, channelID: channelID! } : { kind: 'invalid' };
        const next = parseState(query);
        const reload = this.key(scope) !== this.key(this.scope()) || next.days !== this.state().days || (!this.report() && !this.loading() && !this.failure());
        this.scope.set(scope);
        this.state.set(next);
        if (reload) this.load();
      });
    destroy.onDestroy(() => this.request?.unsubscribe());
  }

  /* ---------- Who and when ---------- */

  readonly creator = computed(() => {
    const s = this.scope();
    return s.kind === 'creator' ? { ...s, platformLabel: PLATFORM_LABEL[s.platform] } : null;
  });
  readonly name = computed(() => this.report()?.name ?? null);
  readonly daysParam = computed(() => daysParams(this.state().days));
  readonly shownDays = computed(() => this.report()?.window.days ?? this.state().days);
  readonly periodChip = computed(() => periodText(this.shownDays()));
  readonly period = computed(() => this.periodChip().toLowerCase());
  readonly stalePeriod = computed(() => !!this.report() && this.shownDays() !== this.state().days);
  readonly windowText = computed(() => {
    const w = this.report()?.window;
    return w ? windowLabel({ ...w, retention_years: 0 }) : '';
  });
  readonly collected = computed(() => {
    const w = this.report()?.window;
    return w ? coverage({ ...w, retention_years: 0 }) : null;
  });
  readonly updated = computed(() => clockTime(this.at()));
  readonly replayQuery = computed(() => {
    const c = this.creator();
    return c ? { platform: c.platform, channelID: c.channelID } : {};
  });

  setDays(days: EngagementDays): void {
    if (days !== this.state().days) this.update({ days, page: 1 });
  }

  /* ---------- The answer ---------- */

  readonly events = computed(() => this.report()?.events ?? []);

  readonly answer = computed(() => {
    const r = this.report();
    if (!r) return null;
    const events = r.events;
    if (!events.length) {
      return { title: `Nothing recorded in the ${this.period()}`, text: 'No stream, use, setup save, payment or visit was seen for this creator.' };
    }
    const streams = events.filter((e) => e.kind === 'stream');
    const used = streams.filter((e) => e.state === 'used').length;
    const offline = events.filter((e) => e.kind === 'offline_use').reduce((n, e) => n + (e.count ?? 1), 0);
    const setups = events.filter((e) => e.kind === 'feature_configured').length;
    const payments = events.filter((e) => e.kind === 'subscription_paid' || e.kind === 'pack_paid').length;
    const title = streams.length
      ? `${plural(streams.length, 'stream')} seen, ${formatNumber(used)} used Dima`
      : r.truncated || r.skipped ? 'No stream in the events shown' : `No stream seen in the ${this.period()}`;
    const parts: string[] = [];
    const last = streams[0];
    if (last) parts.push(`Last stream seen ${dateTime(last.at)}: ${STREAM_WORDS[last.state ?? 'unknown']}`);
    else parts.push("That isn't proof they stopped using Dima");
    if (offline) parts.push(`${plural(offline, 'use')} with no stream linked`);
    if (setups) parts.push(plural(setups, 'setup save'));
    if (payments) parts.push(plural(payments, 'payment'));
    return { title, text: parts.join(' · ') };
  });

  readonly friction = computed(() => this.events().filter((e) => e.friction).length);

  /* ---------- List ---------- */

  readonly counts = computed(() => {
    const out = new Map<TimelineShow, number>();
    for (const s of SHOWS) out.set(s.key, s.key === 'all' ? this.events().length : this.events().filter((e) => e.groups.includes(s.key)).length);
    return out;
  });
  readonly filtered = computed(() => {
    const show = this.state().show;
    return show === 'all' ? this.events() : this.events().filter((e) => e.groups.includes(show));
  });
  readonly shown = computed(() => this.filtered().slice(0, this.state().page * PAGE_SIZE));
  readonly more = computed(() => Math.min(PAGE_SIZE, this.filtered().length - this.shown().length));
  readonly showLabel = computed(() => SHOWS.find((s) => s.key === this.state().show)?.label ?? 'Everything');

  /** Shown events under local day headings, newest first, each with its local time. */
  readonly days = computed(() => {
    const now = Date.now();
    const groups: Array<{ key: string; label: string; events: Array<EventView & { clock: string; full: string }> }> = [];
    for (const e of this.shown()) {
      const key = localDayKey(e.at);
      let group = groups[groups.length - 1];
      if (!group || group.key !== key) {
        group = { key, label: dayLabel(e.at, now), events: [] };
        groups.push(group);
      }
      const date = new Date(e.at);
      group.events.push({ ...e, clock: date.toLocaleTimeString('en-US', { hour: 'numeric', minute: '2-digit' }), full: dateTime(e.at, now) });
    }
    return groups;
  });

  setShow(show: TimelineShow): void {
    this.update({ show: show === this.state().show && show !== 'all' ? 'all' : show, page: 1 });
  }

  showMore(): void {
    this.update({ page: this.state().page + 1 });
  }

  private update(change: Partial<TimelineState>): void {
    void this.router.navigate([], { relativeTo: this.route, queryParams: stateParams(change), queryParamsHandling: 'merge', replaceUrl: true });
  }

  /* ---------- Loading ---------- */

  load(): void {
    this.request?.unsubscribe();
    this.request = undefined;
    const scope = this.scope();
    const key = this.key(scope);
    if (key !== this.shownScope) this.clear();
    if (scope.kind === 'invalid') {
      this.clear();
      this.loading.set(false);
      this.failure.set('invalid');
      return;
    }
    this.loading.set(true);
    // With nothing shown, a retry shows the loading state; with a timeline shown, its stale notice stays until an answer.
    if (!this.report()) this.failure.set(null);
    this.request = this.api.creatorTimeline(this.state().days, { platform: scope.platform, channelID: scope.channelID }).subscribe({
      next: (response) => {
        const view = response && !response.error ? readSafe(response.data) : null;
        if (!view) {
          this.fail('failed');
          return;
        }
        this.report.set(view);
        this.shownScope = key;
        this.at.set(Date.now());
        this.failure.set(null);
        this.loading.set(false);
      },
      error: (error: unknown) => {
        const status = error instanceof HttpErrorResponse ? error.status : 0;
        this.fail(status === 401 || status === 403 ? 'forbidden' : status === 404 ? 'missing' : status === 400 ? 'invalid' : 'failed');
      },
    });
  }

  /** Only a passing failure keeps the shown timeline (marked stale); anything about access or the creator clears it. */
  private fail(failure: Failure): void {
    if (failure !== 'failed') this.clear();
    this.failure.set(failure);
    this.loading.set(false);
  }

  private clear(): void {
    this.shownScope = '';
    this.report.set(null);
    this.at.set(null);
    this.failure.set(null);
  }

  private key(scope: Scope): string {
    return scope.kind === 'creator' ? `${scope.platform}/${scope.channelID}` : 'invalid';
  }
}

function readSafe(raw: unknown): TimelineView | null {
  try {
    return readTimeline(raw);
  } catch {
    return null;
  }
}
