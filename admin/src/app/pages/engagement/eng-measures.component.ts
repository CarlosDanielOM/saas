import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';

import type { EngagementReport } from '../../services/growth-api.service';
import { formatCreditValue, formatCredits, formatNumber } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { actionLabel, metricLine, moduleLabel, reasonLabel } from '../growth/growth-model';

/**
 * What happened in streams besides uses: text-to-speech characters and credits, chat protection actions and the
 * quantities modules report (connections, sessions, tokens). Only stream-linked rows count, and none of them adds
 * to uses or streams.
 */
@Component({
  selector: 'app-eng-measures',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
  styleUrls: ['./engagement-shared.css'],
  styles: `
    .eg-sub {
      margin: 0;
      padding: 0.85rem 1rem 0.35rem;
      border-top: 1px solid var(--line);
      color: var(--muted);
      font-size: 0.74rem;
      font-weight: 800;
      letter-spacing: 0.08em;
      text-transform: uppercase;
    }
    .eg-pad .lf-dl dd small {
      color: var(--muted);
      font-size: 0.74rem;
      font-weight: 600;
    }
    @media (min-width: 640px) {
      .eg-sub {
        padding-inline: 1.25rem;
      }
    }
  `,
  template: `
    @let m = report().measurements;
    <section class="lf-tile lf-tile--flush eg-tile eg-tile--flush" aria-labelledby="eg-meas-title" data-eng-measurements>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="eg-meas-title"><app-icon name="mic" />What streams produced</h2>
      </div>
      @if (!hasAny()) {
        <div class="eg-pad">
          <p class="eg-empty"><app-icon name="info" /><span>No voice, chat protection or module quantities were linked to a stream in this period.</span></p>
        </div>
      } @else {
        <div class="eg-pad" data-eng-tts>
          <dl class="lf-dl">
            <div><dt>Characters read aloud</dt><dd>{{ num(m.tts_characters) }}</dd></div>
            <div>
              <dt>Voice credits spent</dt>
              <dd>{{ credits(m.tts_credits_spent) }} <small>{{ value(m.tts_credits_spent) }}</small></dd>
            </div>
          </dl>
        </div>
        <h3 class="eg-sub" id="eg-mod-actions">Chat protection</h3>
        <div class="eg-pad" data-eng-moderation>
          @if (moderation().length) {
            <dl class="lf-dl" aria-labelledby="eg-mod-actions">
              @for (row of moderation(); track row.key) {
                <div><dt>{{ row.reason }}</dt><dd>{{ row.text }}</dd></div>
              }
            </dl>
          } @else {
            <p class="eg-meta">No chat protection actions during streams.</p>
          }
        </div>
        @if (metricRows().length) {
          <h3 class="eg-sub" id="eg-metrics">Module quantities</h3>
          <div class="eg-pad">
            <dl class="lf-dl" aria-labelledby="eg-metrics">
              @for (row of metricRows(); track row.key) {
                <div><dt>{{ row.label }}</dt><dd>{{ row.line }}</dd></div>
              }
            </dl>
          </div>
        }
      }
      <p class="eg-pad eg-meta">Only what was linked to a stream. Voice credits are the nominal value at 100,000 credits per $1, not money received.</p>
    </section>
  `,
})
export class EngMeasuresComponent {
  readonly report = input.required<EngagementReport>();

  readonly num = formatNumber;
  readonly credits = (value: number) => formatCredits(value, true);
  readonly value = formatCreditValue;

  readonly moderation = computed(() => {
    const byKey = new Map<string, { key: string; reason: string; counts: Map<string, number> }>();
    for (const row of this.report().measurements.moderation) {
      const reason = reasonLabel(row.reason || 'other');
      const entry = byKey.get(reason) ?? { key: reason, reason, counts: new Map<string, number>() };
      entry.counts.set(row.action, (entry.counts.get(row.action) ?? 0) + row.count);
      byKey.set(reason, entry);
    }
    return [...byKey.values()].map((entry) => ({
      key: entry.key,
      reason: entry.reason,
      text: [...entry.counts].map(([action, count]) => actionLabel(action, count)).join(' · '),
    }));
  });

  readonly metricRows = computed(() =>
    Object.entries(this.report().metrics)
      .map(([module, values]) => ({ key: module, label: moduleLabel(module), line: metricLine(values, module) }))
      .filter((row) => row.line),
  );

  readonly hasAny = computed(() => {
    const m = this.report().measurements;
    return m.tts_characters > 0 || m.tts_credits_spent > 0 || this.moderation().length > 0 || this.metricRows().length > 0;
  });
}
