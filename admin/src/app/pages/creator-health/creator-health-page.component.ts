import { HttpErrorResponse } from '@angular/common/http';
import { ChangeDetectionStrategy, Component, DestroyRef, computed, inject, signal } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { ActivatedRoute, Router, RouterLink } from '@angular/router';
import type { Subscription } from 'rxjs';

import type { EngagementDays } from '../../services/growth-api.service';
import { GrowthApiService } from '../../services/growth-api.service';
import { clockTime, formatNumber, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { ReportTabsComponent } from '../../shared/report-tabs/report-tabs.component';
import { SkeletonComponent } from '../../shared/skeleton/skeleton.component';
import { creatorsParams } from '../creators/creators-links';
import { PERIODS, periodText } from '../engagement/engagement-model';
import { coverage, moduleLabel, windowLabel } from '../growth/growth-model';
import {
  HEALTH_FLOOR_LABEL,
  LOOKBACK_DAYS,
  LOOK_SHOWS,
  MIN_DROP_POINTS,
  MIN_KNOWN,
  OUTCOMES,
  PAGE_SIZE,
  SHOWS,
  SORTS,
  type HealthReportView,
  type HealthShow,
  type HealthState,
  baseRows,
  compareStart,
  parseState,
  readHealth,
  showDef,
  sortRows,
  stateParams,
} from './creator-health-model';
import { HealthRowComponent } from './health-row.component';
import { HealthSectionsComponent } from './health-sections.component';

type Failure = 'forbidden' | 'failed';

/** What the answer says about each sign, and the label its button reads out. */
const LOOK_WORDS: Record<string, { one: string; many: string }> = {
  setup_unused: { one: 'setup not used on the first stream', many: 'setups not used on the first stream' },
  live_no_use: { one: 'live with no use', many: 'live with no use' },
  signup: { one: 'signed up, no setup', many: 'signed up, no setup' },
  inactive: { one: 'not active now', many: 'not active now' },
  dropped: { one: 'with a feature unused now', many: 'with a feature unused now' },
  declining: { one: 'using Dima less live', many: 'using Dima less live' },
};

/**
 * Creator health: "Who needs help getting the bot working or has stopped using it on stream, and what happened?"
 *
 * One request per period (`?days=`), then filters, search, sort, paging and the open row work on the rows in the
 * browser and live in the URL, so a link or Back restores the view. The list opens on "Needs a look"; Everyone is
 * one tap away, and from the zero state too. Signs come straight from each row: no score, no prediction, and silence
 * is never read as someone leaving. Comparisons with the period before wait until it is fully collected.
 */
@Component({
  selector: 'app-creator-health-page',
  templateUrl: './creator-health-page.component.html',
  styleUrl: './creator-health-page.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, ReportTabsComponent, IconComponent, SkeletonComponent, HealthRowComponent, HealthSectionsComponent],
})
export class CreatorHealthPageComponent {
  private readonly api = inject(GrowthApiService);
  private readonly route = inject(ActivatedRoute);
  private readonly router = inject(Router);

  readonly periods = PERIODS;
  readonly sorts = SORTS;
  readonly num = formatNumber;
  readonly plural = plural;
  readonly floorLabel = HEALTH_FLOOR_LABEL;
  readonly lookback = LOOKBACK_DAYS;
  readonly minKnown = MIN_KNOWN;
  readonly minDrop = MIN_DROP_POINTS;

  readonly state = signal<HealthState>(parseState(this.route.snapshot.queryParamMap));
  readonly report = signal<HealthReportView | null>(null);
  readonly loading = signal(false);
  readonly failure = signal<Failure | null>(null);
  readonly at = signal<number | null>(null);
  readonly searchInput = signal(this.state().q);
  private request?: Subscription;
  private searchTimer?: ReturnType<typeof setTimeout>;

  constructor() {
    const destroy = inject(DestroyRef);
    this.route.queryParamMap.pipe(takeUntilDestroyed(destroy)).subscribe((query) => {
      const next = parseState(query);
      const reload = next.days !== this.state().days || (!this.report() && !this.loading());
      clearTimeout(this.searchTimer);
      this.state.set(next);
      if (next.q !== this.searchInput().trim()) this.searchInput.set(next.q);
      if (reload) this.load();
    });
    destroy.onDestroy(() => {
      this.request?.unsubscribe();
      clearTimeout(this.searchTimer);
    });
  }

  /* ---------- Period ---------- */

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
  readonly compare = computed(() => this.report()?.compare ?? 'none');
  readonly startDay = computed(() => compareStart(this.shownDays()));
  readonly updated = computed(() => clockTime(this.at()));
  readonly creatorsLink = computed(() => creatorsParams({ days: this.state().days }));

  setDays(days: EngagementDays): void {
    if (days !== this.state().days) this.update({ days, page: 1 });
  }

  /* ---------- Rows ---------- */

  readonly rows = computed(() => this.report()?.rows ?? []);
  /** Signs that need the period before are hidden until it's fully collected; a link to one opens "Needs a look". */
  readonly shows = computed(() => SHOWS.filter((s) => !s.gated || this.compare() === 'full'));
  readonly show = computed<HealthShow>(() => (this.shows().some((s) => s.key === this.state().show) ? this.state().show : 'look'));
  readonly base = computed(() => baseRows(this.rows(), this.state(), this.compare()));
  readonly counts = computed(() => {
    const base = this.base();
    const out = new Map<HealthShow, number>();
    for (const s of this.shows()) out.set(s.key, base.filter(s.test).length);
    return out;
  });
  readonly filtered = computed(() => sortRows(this.base().filter(showDef(this.show()).test), this.state().sort));
  readonly shown = computed(() => this.filtered().slice(0, this.state().page * PAGE_SIZE));
  readonly more = computed(() => Math.min(PAGE_SIZE, this.filtered().length - this.shown().length));
  readonly showLabel = computed(() => showDef(this.show()).label);

  /** Outcome and feature filters set from the sections, each with a chip to remove it. */
  readonly applied = computed(() => {
    const s = this.state();
    const out: Array<{ key: 'first' | 'dropped'; label: string }> = [];
    if (s.first) out.push({ key: 'first', label: `First stream: ${OUTCOMES.find((o) => o.key === s.first)!.label.toLowerCase()}` });
    if (s.dropped && this.compare() === 'full') out.push({ key: 'dropped', label: `${moduleLabel(s.dropped)} unused now` });
    return out;
  });

  /* ---------- The answer ---------- */

  readonly answer = computed(() => {
    const r = this.report();
    if (!r) return null;
    const rows = this.rows();
    if (!rows.length) {
      return {
        title: `No creators in the ${this.period()}`,
        text: 'A creator shows up after a signup, a setup save, a feature use or a stream Dima sees.',
        look: 0,
      };
    }
    const look = rows.filter((row) => row.signals.look).length;
    const active = rows.filter((row) => row.current.active).length;
    const live = rows.filter((row) => row.current.streams > 0).length;
    if (!look) {
      return {
        title: `Nobody needs a look in the ${this.period()}`,
        text: `${plural(rows.length, 'creator')} listed: ${formatNumber(active)} active, ${formatNumber(live)} seen live.`,
        look,
      };
    }
    return {
      title: `${plural(look, 'creator')} may need a look`,
      text: `Out of ${formatNumber(rows.length)} listed: ${formatNumber(active)} active, ${formatNumber(live)} seen live.`,
      look,
    };
  });

  /** One button per sign with creators behind it, in the list's order. */
  readonly attention = computed(() => {
    const rows = this.rows();
    return LOOK_SHOWS.filter((key) => this.shows().some((s) => s.key === key))
      .map((key) => {
        const n = rows.filter(showDef(key).test).length;
        const words = LOOK_WORDS[key];
        const text = `${formatNumber(n)} ${n === 1 ? words.one : words.many}`;
        return { key, n, text, label: `${text}: show who` };
      })
      .filter((item) => item.n > 0);
  });

  /* ---------- State changes ---------- */

  update(change: Partial<HealthState>): void {
    clearTimeout(this.searchTimer);
    if (change.q === undefined && this.searchInput().trim() !== this.state().q) {
      change = { ...change, q: this.searchInput().trim(), page: 1 };
    }
    void this.router.navigate([], {
      relativeTo: this.route,
      queryParams: stateParams(change),
      queryParamsHandling: 'merge',
      replaceUrl: true,
    });
  }

  /** Filter changes start the list from the top again. */
  filter(change: Partial<HealthState>): void {
    this.update({ ...change, page: 1 });
  }

  setShow(key: HealthShow): void {
    this.filter({ show: key === this.show() && key !== 'look' ? 'look' : key });
  }

  /** From a section below the list: apply, then bring the list into view with focus on its heading. */
  pick(change: Partial<HealthState>): void {
    // Summary totals cover the entire list, even during a local search.
    this.searchInput.set('');
    this.filter({ first: null, dropped: null, ...change, q: '' });
    setTimeout(() => {
      const heading = document.getElementById('hl-list-title');
      if (!heading) return;
      const reduce = typeof matchMedia === 'function' && matchMedia('(prefers-reduced-motion: reduce)').matches;
      heading.scrollIntoView({ behavior: reduce ? 'auto' : 'smooth', block: 'start' });
      heading.focus({ preventScroll: true });
    });
  }

  remove(key: 'first' | 'dropped'): void {
    this.filter(key === 'first' ? { first: null } : { dropped: null });
  }

  clearAll(): void {
    clearTimeout(this.searchTimer);
    this.searchInput.set('');
    this.filter({ show: 'look', first: null, dropped: null, q: '' });
  }

  showEveryone(): void {
    clearTimeout(this.searchTimer);
    this.searchInput.set('');
    this.filter({ show: 'all', first: null, dropped: null, q: '' });
  }

  onSearch(value: string): void {
    this.searchInput.set(value);
    clearTimeout(this.searchTimer);
    this.searchTimer = setTimeout(() => this.filter({ q: value }), 250);
  }

  submitSearch(): void {
    clearTimeout(this.searchTimer);
    this.filter({ q: this.searchInput() });
  }

  clearSearch(input: HTMLInputElement): void {
    clearTimeout(this.searchTimer);
    this.searchInput.set('');
    this.filter({ q: '' });
    input.focus();
  }

  toggle(key: string): void {
    this.update({ open: this.state().open === key ? null : key });
  }

  showMore(): void {
    this.update({ page: this.state().page + 1 });
  }

  /* ---------- Loading ---------- */

  load(): void {
    this.request?.unsubscribe();
    const days = this.state().days;
    this.loading.set(true);
    this.request = this.api.creatorHealth(days).subscribe({
      next: (response) => {
        const view = response && !response.error ? readSafe(response.data) : null;
        if (!view) {
          this.fail('failed');
          return;
        }
        this.report.set(view);
        this.at.set(Date.now());
        this.failure.set(null);
        this.loading.set(false);
      },
      error: (error: unknown) => {
        const status = error instanceof HttpErrorResponse ? error.status : 0;
        this.fail(status === 401 || status === 403 ? 'forbidden' : 'failed');
      },
    });
  }

  /** Lost owner access drops the named list at once, even on a refresh; a passing failure keeps it as stale. */
  private fail(failure: Failure): void {
    if (failure === 'forbidden') {
      this.report.set(null);
      this.at.set(null);
    }
    this.failure.set(failure);
    this.loading.set(false);
  }
}

/** The reader never throws on odd data; this keeps a bug in it from leaving the page loading forever. */
function readSafe(raw: unknown): HealthReportView | null {
  try {
    return readHealth(raw);
  } catch {
    return null;
  }
}
