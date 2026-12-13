import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import type { HealthReport } from '../../services/growth-api.service';
import { IconComponent } from '../../shared/icon/icon.component';
import { clockTime, relativeTime } from '../../shared/format';
import { formatSeconds, utcDay } from '../growth/growth-model';
import { commercialStatus, counts, producerStatus, queueStatus } from './insights-health';
import { COMMERCIAL_SOURCES, PRODUCERS, QUEUES, labelOf } from './insights-model';

const CHIP = {
  ok: ['lf-chip lf-chip--ok', 'Flowing'],
  silent: ['lf-chip lf-chip--warn', 'Silent'],
  backlog: ['lf-chip lf-chip--warn', 'Backed up'],
  dead: ['lf-chip lf-chip--danger', 'Undeliverable'],
  halted: ['lf-chip lf-chip--danger', 'Stopped'],
  failing: ['lf-chip lf-chip--warn', 'Failing'],
  behind: ['lf-chip lf-chip--warn', 'Behind'],
  unknown: ['lf-chip lf-chip--muted', 'Waiting'],
} as const;
/** A healthy row from a report that failed to refresh isn't shown as green. */
const STALE_OK = ['lf-chip lf-chip--muted', 'Was flowing'] as const;

/**
 * Is data reaching the growth engine? Producer heartbeats, delivery queues and payment collection,
 * straight from the health report. Counters run since tracking began; nothing is estimated.
 */
@Component({
  selector: 'app-ins-health',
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
    .ins-hh__sub {
      padding: 0.35rem 0 0;
    }
    .lf-row__meta + .lf-row__meta {
      margin-top: 0.1rem;
    }
    .ins-hh__warn {
      color: var(--warn);
      font-weight: 700;
    }
    @media (min-width: 640px) {
      .lf-rows {
        margin: 0 -1.25rem;
      }
    }
  `,
  template: `
    <section class="lf-tile ins-tile" aria-labelledby="ins-hh-title">
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="ins-hh-title"><app-icon name="monitor" />Is data reaching the engine?</h3>
        <span class="lf-chip lf-chip--muted">As of {{ asOf() }}</span>
      </div>

      <p class="ins-sub ins-hh__sub" id="ins-hh-producers">Services sending data</p>
      @if (producers().length) {
        <ul class="lf-rows" aria-labelledby="ins-hh-producers">
          @for (p of producers(); track p.name) {
            <li class="lf-row" [id]="'ins-producer-' + p.name" tabindex="-1" [attr.data-ins-producer]="p.name" [attr.data-status]="p.status">
              <div class="lf-row__main">
                <span class="lf-row__title">{{ p.label }}<span [class]="p.chip[0]">{{ p.chip[1] }}</span></span>
                <span class="lf-row__meta">{{ p.seen }} · {{ p.event }}</span>
                <span class="lf-row__meta">{{ p.counts }}</span>
              </div>
            </li>
          }
        </ul>
      } @else {
        <p class="ins-empty"><app-icon name="info" /><span>No service has sent a heartbeat yet, so whether data flows is unknown.</span></p>
      }

      <p class="ins-sub ins-hh__sub" id="ins-hh-queues">Delivery queues</p>
      @if (queues().length) {
        <ul class="lf-rows" aria-labelledby="ins-hh-queues">
          @for (q of queues(); track q.name) {
            <li class="lf-row" [id]="'ins-queue-' + q.name" tabindex="-1" [attr.data-ins-queue]="q.name" [attr.data-status]="q.status">
              <div class="lf-row__main">
                <span class="lf-row__title">{{ q.label }}<span [class]="q.chip[0]">{{ q.chip[1] }}</span></span>
                <span class="lf-row__meta" [class.ins-hh__warn]="q.status !== 'ok'">{{ q.now }}</span>
                <span class="lf-row__meta">{{ q.counts }}</span>
              </div>
            </li>
          }
        </ul>
      } @else {
        <p class="ins-empty"><app-icon name="info" /><span>No delivery queue has reported yet.</span></p>
      }

      <p class="ins-sub ins-hh__sub" id="ins-hh-commercial">Payment collection</p>
      @if (commercial().length) {
        <ul class="lf-rows" aria-labelledby="ins-hh-commercial">
          @for (c of commercial(); track c.source) {
            <li class="lf-row" [id]="'ins-commercial-' + c.source" tabindex="-1" [attr.data-ins-commercial]="c.source" [attr.data-status]="c.status">
              <div class="lf-row__main">
                <span class="lf-row__title">{{ c.label }}<span [class]="c.chip[0]">{{ c.chip[1] }}</span></span>
                <span class="lf-row__meta" [class.ins-hh__warn]="c.status !== 'ok'">{{ c.now }}</span>
                <span class="lf-row__meta">{{ c.counts }}</span>
              </div>
            </li>
          }
        </ul>
      } @else {
        <p class="ins-empty"><app-icon name="info" /><span>Payment collection hasn't started, so payments are unknown, not zero.</span></p>
      }

      <details class="lf-more ins-how">
        <summary>What these mean<app-icon name="down" /></summary>
        <div class="lf-more__body ins-meta">
          <ul>
            <li><b>Silent:</b> no heartbeat for more than 5 minutes. Each service sends one every minute while it runs.</li>
            <li><b>Backed up:</b> the oldest event due for delivery has waited more than 5 minutes. <b>Undeliverable:</b> events the engine rejected or that ran out of retries.</li>
            <li>Queued and dropped are best-effort counts since tracking began; a dropped event is lost, and losses are never estimated.</li>
            <li>Payment counts run since collection started (its cutoff). Lag measures how far collection is behind now. A delay of about a minute is expected.</li>
          </ul>
        </div>
      </details>
    </section>
  `,
})
export class InsightsHealthComponent {
  readonly health = input.required<HealthReport>();
  /** The last refresh failed, so this is an older report. */
  readonly stale = input(false);
  private readonly chip = (status: keyof typeof CHIP): readonly [string, string] => (status === 'ok' && this.stale() ? STALE_OK : CHIP[status]);

  private readonly now = computed(() => Date.parse(this.health().as_of) || Date.now());
  private readonly ago = (value: string | null): string => relativeTime(value, this.now());
  readonly asOf = computed(() => clockTime(this.health().as_of));

  readonly producers = computed(() =>
    this.health().producers.map((p) => {
      const status = producerStatus(p, this.health().as_of);
      return {
        name: p.name,
        label: labelOf(PRODUCERS, p.name),
        status,
        chip: this.chip(status),
        seen: p.last_seen_at ? `Heartbeat ${this.ago(p.last_seen_at)}` : 'No heartbeat yet',
        event: p.last_event_at ? `last event ${this.ago(p.last_event_at)}` : 'no event yet',
        counts: counts([[p.queued, 'queued'], [p.dropped, 'dropped']]),
      };
    }),
  );

  readonly queues = computed(() =>
    this.health().queues.map((q) => {
      const status = queueStatus(q);
      const oldest = q.oldest_due_seconds === null ? 'nothing due' : `oldest due ${formatSeconds(q.oldest_due_seconds)} ago`;
      return {
        name: q.name,
        label: labelOf(QUEUES, q.name),
        status,
        chip: this.chip(status),
        now: `${counts([[q.pending, 'waiting'], [q.dead, 'undeliverable']])} · ${oldest}`,
        counts: counts([[q.accepted, 'accepted'], [q.deduplicated, 'duplicates'], [q.rejected, 'rejected'], [q.exhausted, 'out of retries']]),
      };
    }),
  );

  readonly commercial = computed(() =>
    this.health().commercial.map((c) => {
      const status = commercialStatus(c);
      const scan = c.last_scan_at ? `Last scan ${this.ago(c.last_scan_at)}` : 'No scan yet';
      const lag = c.lag_seconds === null ? 'lag unknown' : `${formatSeconds(c.lag_seconds)} behind`;
      return {
        source: c.source,
        label: labelOf(COMMERCIAL_SOURCES, c.source),
        status,
        chip: this.chip(status),
        now: `${scan} · ${lag}${c.failures ? ` · ${counts([[c.failures, 'failures']])}` : ''}`,
        counts: `Since ${utcDay(c.cutoff_at, true)}: ${counts([[c.accepted, 'accepted'], [c.deduplicated, 'duplicates'], [c.rejected, 'rejected']])}`,
      };
    }),
  );
}
