import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import type { InsightsReport } from '../../services/growth-api.service';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatNumber, plural, relativeTime } from '../../shared/format';
import { feedStatus } from './insights-health';
import { FEEDS, labelOf } from './insights-model';
import { moduleLabel } from '../growth/growth-model';

const FEED_ORDER = ['acquisition', 'enrollment', 'runtime', 'product', 'commercial'];
// The engine's vocabulary is wider than the dashboard saves and runtime
// outcomes currently wired in dimabot. A missing hook cannot measure zero.
const SAVE_SOURCES = new Set(['commands', 'tts', 'timers', 'alerts', 'overlays', 'triggers', 'pets']);
const USE_SOURCES = new Set([...SAVE_SOURCES, 'moderation', 'ai']);
const CHIP = {
  ok: ['lf-chip lf-chip--ok', 'Receiving'],
  stale: ['lf-chip lf-chip--warn', 'Stale'],
  quiet: ['lf-chip lf-chip--muted', 'Quiet'],
} as const;
/** A receiving feed from a report that failed to refresh isn't shown as green. */
const STALE_OK = ['lf-chip lf-chip--muted', 'Was receiving'] as const;

/**
 * What each feed and module recorded in the picked period, compared with the equal period before.
 * A feed is stale when it is normally active and nothing arrived for 48 hours before the report end.
 */
@Component({
  selector: 'app-ins-feeds',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
  styleUrls: ['./insights-shared.css'],
  styles: `
    .lf-rows {
      margin: 0 -1rem;
    }
    .lf-row {
      align-items: flex-start;
    }
    .lf-row__value small {
      display: block;
      color: var(--muted);
      font-size: 0.72rem;
      font-weight: 600;
      text-align: right;
    }
    .ins-fd__mods {
      margin: 0 -1rem;
    }
    @media (min-width: 640px) {
      .lf-rows,
      .ins-fd__mods {
        margin: 0 -1.25rem;
      }
    }
    .ins-fd__mods .lf-rows {
      margin: 0;
    }
  `,
  template: `
    <section class="lf-tile ins-tile" aria-labelledby="ins-fd-title" data-ins-feeds>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="ins-fd-title"><app-icon name="history" />What each feed received</h3>
        <span class="lf-chip lf-chip--muted">{{ periodChip() }}</span>
      </div>

      @if (feeds().length) {
        <ul class="lf-rows" aria-label="Feeds">
          @for (f of feeds(); track f.source) {
            <li class="lf-row" [id]="'ins-feed-' + f.source" tabindex="-1" [attr.data-ins-feed]="f.source" [attr.data-status]="f.status">
              <div class="lf-row__main">
                <span class="lf-row__title">{{ f.label }}<span [class]="f.chip[0]">{{ f.chip[1] }}</span></span>
                <span class="lf-row__meta">{{ f.last }}</span>
              </div>
              <span class="lf-row__value">{{ num(f.events) }}<small>{{ num(f.previous) }} before</small></span>
            </li>
          }
        </ul>
      } @else {
        <p class="ins-empty"><app-icon name="info" /><span>No feed has reported coverage for this period.</span></p>
      }

      <details class="lf-more ins-fd__mods" data-ins-modules>
        <summary>{{ usedModules() }} of {{ trackedModules() }} tracked modules used in this period<app-icon name="down" /></summary>
        @if (modules().length) {
          <ul class="lf-rows" aria-label="Modules">
            @for (m of modules(); track m.module) {
              <li class="lf-row" [attr.data-ins-module]="m.module">
                <div class="lf-row__main">
                  <span class="lf-row__title">{{ m.label }}</span>
                  <span class="lf-row__meta">{{ m.last }}</span>
                </div>
                <span class="lf-row__value">{{ m.useTracked ? plural(m.uses, 'use') : '—' }}<small>{{ m.saveTracked ? plural(m.saves, 'save') : '—' }}</small></span>
              </li>
            }
          </ul>
        } @else {
          <p class="lf-more__body ins-meta">No modules are recognized yet.</p>
        }
      </details>
      <p class="ins-meta">Counts for this period, with the equal period before. Missing data isn't proof that nothing happened.</p>
    </section>
  `,
})
export class InsightsFeedsComponent {
  readonly report = input.required<InsightsReport>();
  readonly periodChip = input('Last 30 days');
  /** The last refresh failed, so these are older numbers. */
  readonly stale = input(false);

  readonly num = formatNumber;
  readonly plural = plural;
  private readonly end = computed(() => Date.parse(this.report().window?.to) || Date.now());

  readonly feeds = computed(() => {
    const r = this.report();
    return [...r.coverage]
      .sort((a, b) => (FEED_ORDER.indexOf(a.source) + 1 || 99) - (FEED_ORDER.indexOf(b.source) + 1 || 99))
      .map((f) => {
        const status = feedStatus(f, r.window.to, r.window.days);
        return {
          source: f.source,
          label: labelOf(FEEDS, f.source),
          status,
          chip: status === 'ok' && this.stale() ? STALE_OK : CHIP[status],
          events: f.events,
          previous: f.previous_events,
          last: f.last_at ? `Last received ${relativeTime(f.last_at, this.end())}` : 'Nothing received yet',
        };
      });
  });

  readonly modules = computed(() =>
    [...this.report().modules]
      .sort((a, b) => b.uses - a.uses || b.saves - a.saves || a.module.localeCompare(b.module))
      .map((m) => {
        const useTracked = USE_SOURCES.has(m.module) || !!m.last_use_at;
        const saveTracked = SAVE_SOURCES.has(m.module) || !!m.last_save_at;
        const use = m.last_use_at ? `last used ${relativeTime(m.last_use_at, this.end())}` : useTracked ? 'no use recorded' : 'usage not tracked';
        const save = m.last_save_at ? `last saved ${relativeTime(m.last_save_at, this.end())}` : saveTracked ? 'no save recorded' : 'saves not tracked';
        const last = `${use.charAt(0).toUpperCase()}${use.slice(1)} · ${save}`;
        return { ...m, label: moduleLabel(m.module), last, useTracked, saveTracked };
      }),
  );
  readonly usedModules = computed(() => this.modules().filter((m) => m.uses > 0).length);
  readonly trackedModules = computed(() => this.modules().filter((m) => m.useTracked).length);
}
