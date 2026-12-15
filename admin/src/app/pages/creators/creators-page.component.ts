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
import { PERIODS, PLATFORM_LABEL, periodText } from '../engagement/engagement-model';
import { COLLECTION_START_LABEL, collectionDay, coverage, moduleLabel, previousPeriod, windowLabel } from '../growth/growth-model';
import { HEALTH_PATH, daysParams } from '../creator-health/creator-health-links';
import { CreatorRowComponent } from './creator-row.component';
import type { CreatorFilter } from './creators-links';
import {
  FILTERS,
  PAGE_SIZE,
  PLAN_LABEL,
  SORTS,
  type CreatorsState,
  type CreatorsView,
  bandText,
  baseRows,
  filterDef,
  moduleOptions,
  parseState,
  readCreators,
  sortRows,
  stateParams,
} from './creators-model';
import { CreatorsSheetComponent } from './creators-sheet.component';

type Failure = 'forbidden' | 'failed';

interface Applied {
  key: 'filter' | 'module' | 'band' | 'plan' | 'platform';
  label: string;
}

/**
 * Creators: "Who's using Dima, and where might a creator be getting stuck?"
 *
 * One request per period (`?days=`), then search, filters, sort, paging and the open row work on the rows in the
 * browser and live in the URL, so a link or Back restores the view. Names are private to this owner console. Every
 * count here is a count of listed creators; the reports' totals can be higher by the creators without a safe
 * identity, which the page says.
 */
@Component({
  selector: 'app-creators-page',
  templateUrl: './creators-page.component.html',
  styleUrl: './creators-page.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, ReportTabsComponent, IconComponent, SkeletonComponent, CreatorRowComponent, CreatorsSheetComponent],
})
export class CreatorsPageComponent {
  private readonly api = inject(GrowthApiService);
  private readonly route = inject(ActivatedRoute);
  private readonly router = inject(Router);

  readonly periods = PERIODS;
  readonly sorts = SORTS;
  readonly chips = FILTERS.filter((f) => f.common);
  readonly startLabel = COLLECTION_START_LABEL;
  readonly num = formatNumber;
  readonly plural = plural;

  readonly state = signal<CreatorsState>(parseState(this.route.snapshot.queryParamMap));
  readonly report = signal<CreatorsView | null>(null);
  readonly loading = signal(false);
  readonly failure = signal<Failure | null>(null);
  readonly at = signal<number | null>(null);
  readonly sheetOpen = signal(false);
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
  readonly before = computed(() => (this.shownDays() === 365 ? 'the year before' : `the ${this.shownDays()} days before`));
  readonly beforeTitle = computed(() => this.before().charAt(0).toUpperCase() + this.before().slice(1));
  readonly stalePeriod = computed(() => !!this.report() && this.shownDays() !== this.state().days);
  readonly windowText = computed(() => {
    const w = this.report()?.window;
    return w ? windowLabel({ ...w, retention_years: 0 }) : '';
  });
  readonly collected = computed(() => {
    const w = this.report()?.window;
    return w ? coverage({ ...w, retention_years: 0 }) : null;
  });
  /** Whether the equal period before has data, so "new or back", "kept" and "stopped" mean something. */
  readonly compare = computed(() => {
    const w = this.report()?.window;
    return w ? previousPeriod({ ...w, retention_years: 0 }) : 'none';
  });
  readonly compareFrom = computed(() => collectionDay(this.shownDays()));
  readonly compareFull = computed(() => collectionDay(this.shownDays() * 2));
  readonly updated = computed(() => clockTime(this.at()));
  /** Creator health for the same period: a plain link, so this page sends nothing for it. */
  readonly healthPath = HEALTH_PATH;
  readonly healthParams = computed(() => daysParams(this.state().days));

  setDays(days: EngagementDays): void {
    if (days !== this.state().days) this.update({ days, page: 1 });
  }

  /* ---------- Rows ---------- */

  readonly rows = computed(() => this.report()?.rows ?? []);
  readonly base = computed(() => baseRows(this.rows(), this.state()));
  readonly counts = computed(() => {
    const base = this.base();
    const out = new Map<CreatorFilter, number>();
    for (const f of FILTERS) out.set(f.key, base.filter(f.test).length);
    return out;
  });
  readonly filtered = computed(() => sortRows(this.base().filter(filterDef(this.state().filter).test), this.state().sort));
  readonly shown = computed(() => this.filtered().slice(0, this.state().page * PAGE_SIZE));
  readonly more = computed(() => Math.min(PAGE_SIZE, this.filtered().length - this.shown().length));
  readonly modules = computed(() => moduleOptions(this.rows(), this.state().module));

  /** The chip strip, plus the current filter when it lives in the sheet, so what's on is always visible. */
  readonly strip = computed(() => {
    const current = filterDef(this.state().filter);
    return current.common ? this.chips : [...this.chips, current];
  });

  /** The sheet's filters that are on, each with a chip to remove it. */
  readonly applied = computed<Applied[]>(() => {
    const s = this.state();
    const out: Applied[] = [];
    if (s.module) out.push({ key: 'module', label: `${moduleLabel(s.module)}${s.live ? ' during streams' : ''}` });
    if (s.band) out.push({ key: 'band', label: bandText(s.band, s.live) });
    if (s.plan) out.push({ key: 'plan', label: PLAN_LABEL[s.plan] });
    if (s.platform) out.push({ key: 'platform', label: `Has a ${PLATFORM_LABEL[s.platform]} account` });
    return out;
  });
  readonly activeFilters = computed(() => this.applied().length + (this.state().filter !== 'all' ? 1 : 0) + (this.state().q ? 1 : 0));
  readonly sheetFilters = computed(() => this.applied().length + (filterDef(this.state().filter).common ? 0 : 1));

  /* ---------- The answer ---------- */

  readonly totals = computed(() => {
    const rows = this.rows();
    const n = (test: (r: (typeof rows)[number]) => boolean) => rows.filter(test).length;
    return {
      all: rows.length,
      active: n((r) => r.active),
      used: n((r) => r.uses > 0),
      enabledOnly: n((r) => r.enabled_only),
      stopped: n((r) => r.previous && !r.active),
      quiet: n((r) => r.quiet_enabled > 0),
      off: n((r) => r.disabled > 0),
    };
  });

  readonly answer = computed(() => {
    const r = this.report();
    if (!r) return null;
    const t = this.totals();
    if (!t.all) {
      return {
        title: `No creators in the ${this.period()}`,
        text: `A creator shows up after a feature use, a stream Dima sees, or activity in ${this.before()}.`,
      };
    }
    const title = t.active ? `${plural(t.active, 'creator')} active in the ${this.period()}` : `No creator active in the ${this.period()}`;
    const parts: string[] = [];
    if (t.active) parts.push(`${formatNumber(t.used)} used a feature`);
    if (t.enabledOnly) parts.push(`${formatNumber(t.enabledOnly)} bot on only`);
    const text = parts.length ? parts.join(' · ') : 'Seen live or active before, with no use or bot-on stream now.';
    return { title, text };
  });

  /** Signs worth a look, each showing the creators behind it. Signs, not proof that anyone is stuck. */
  readonly attention = computed(() => {
    const t = this.totals();
    const items: Array<{ key: CreatorFilter; text: string; label: string }> = [];
    if (this.compare() !== 'none' && t.stopped) {
      items.push({ key: 'stopped', text: `${formatNumber(t.stopped)} stopped`, label: `${formatNumber(t.stopped)} stopped: show who` });
    }
    if (t.quiet) {
      items.push({
        key: 'quiet_enabled',
        text: `${formatNumber(t.quiet)} bot on, no use`,
        label: `${formatNumber(t.quiet)} bot on, no use: show who went live with the bot on and used nothing`,
      });
    }
    if (t.off) items.push({ key: 'disabled', text: `${formatNumber(t.off)} bot off`, label: `${formatNumber(t.off)} bot off: show who streamed with the bot off` });
    return items;
  });

  /* ---------- State changes ---------- */

  update(change: Partial<CreatorsState>): void {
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
  filter(change: Partial<CreatorsState>): void {
    this.update({ ...change, page: 1 });
  }

  setFilter(key: CreatorFilter): void {
    this.filter({ filter: key === this.state().filter && key !== 'all' ? 'all' : key });
  }

  remove(key: Applied['key']): void {
    if (key === 'band') this.filter({ band: null, live: this.state().module ? this.state().live : false });
    else if (key === 'module') this.filter({ module: null, live: this.state().band ? this.state().live : false });
    else if (key === 'plan') this.filter({ plan: null });
    else if (key === 'platform') this.filter({ platform: null });
    else this.filter({ filter: 'all' });
  }

  clearAll(): void {
    clearTimeout(this.searchTimer);
    this.searchInput.set('');
    this.filter({ filter: 'all', module: null, live: false, band: null, plan: null, platform: null, q: '' });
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
    this.request = this.api.creators(days).subscribe({
      next: (response) => {
        const view = response && !response.error ? readCreatorsSafe(response.data) : null;
        if (!view) {
          this.fail('failed');
          return;
        }
        this.report.set(view);
        this.at.set(Date.now());
        this.failure.set(null);
        this.loading.set(false);
      },
      error: (error: unknown) => this.fail(error instanceof HttpErrorResponse && error.status === 403 ? 'forbidden' : 'failed'),
    });
  }

  private fail(failure: Failure): void {
    this.failure.set(failure);
    this.loading.set(false);
  }
}

/** The reader never throws on odd data; this keeps a bug in it from leaving the page loading forever. */
function readCreatorsSafe(raw: unknown): CreatorsView | null {
  try {
    return readCreators(raw);
  } catch {
    return null;
  }
}
