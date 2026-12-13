import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatCreditValue, formatCredits, formatNumber, plural } from '../../shared/format';
import { type Measurements, actionLabel, barWidth, commandKindLabel, formatSeconds, reasonLabel, shareOf, sum, voiceTierLabel } from './growth-model';

interface Split {
  key: string;
  label: string;
  count: number;
  share: string;
  width: number;
}

function split(map: Record<string, number> | undefined, label: (key: string) => string): Split[] {
  const entries = Object.entries(map ?? {}).filter(([, count]) => count > 0);
  const total = sum(entries.map(([, count]) => count));
  return entries
    .sort(([, a], [, b]) => b - a)
    .map(([key, count]) => ({ key, label: label(key), count, share: shareOf(count, total), width: barWidth(count, total) }));
}

/**
 * What the modules measured in the chosen period (speech, command kinds, overlay and stream time) and the
 * chat protection actions by category. Counts describe actions, never unique accounts.
 */
@Component({
  selector: 'app-growth-measures',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
  styleUrls: ['./growth-shared.css'],
  styles: `
    :host(.gr-measures) {
      display: grid;
      gap: 0.85rem;
      align-items: stretch;
    }
    .gr-measure-tile {
      container-type: inline-size;
    }
    .gr-grid2 {
      display: grid;
      gap: 0.85rem;
    }
    .gr-block {
      display: grid;
      gap: 0.45rem;
      align-content: start;
    }
    .gr-block h4 {
      font-size: 0.9rem;
      font-weight: 750;
    }
    .gr-block .lf-bars__row {
      padding-inline: 0;
    }
    .gr-mod-total {
      font-size: 0.92rem;
    }
    @container (min-width: 32rem) {
      .gr-grid2 {
        grid-template-columns: repeat(2, minmax(0, 1fr));
        column-gap: 1.25rem;
      }
    }
    @media (min-width: 960px) {
      :host(.gr-measures) {
        grid-template-columns: minmax(0, 7fr) minmax(0, 5fr);
      }
    }
  `,
  template: `
    @let m = measurements();
    <section class="lf-tile gr-tile gr-measure-tile" aria-labelledby="gr-measure-title" data-growth-measurements>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="gr-measure-title"><app-icon name="mic" />What the modules measured</h3>
        <span class="lf-chip lf-chip--muted">{{ periodChip() }}</span>
      </div>

      <div class="gr-grid2">
        <div class="gr-block" data-growth-measure="speech">
          <h4>Text to speech</h4>
          <dl class="lf-dl">
            <div>
              <dt>Characters read</dt>
              <dd>{{ num(m.tts_characters) }}</dd>
            </div>
            <div>
              <dt>Credits reported</dt>
              <dd>{{ credits(m.tts_credits_spent) }} <span class="gr-meta">{{ value(m.tts_credits_spent) }}</span></dd>
            </div>
          </dl>
          @if (voices().length) {
            <ul class="lf-bars" aria-label="Speech by voice tier">
              @for (row of voices(); track row.key) {
                <li class="lf-bars__row" [attr.data-growth-voice]="row.key">
                  <span class="lf-bars__name">{{ row.label }}</span>
                  <span class="lf-bars__value">{{ num(row.count) }}<small>{{ row.share }}</small></span>
                  <span class="lf-bar" aria-hidden="true"><span [style.width.%]="row.width"></span></span>
                </li>
              }
            </ul>
          }
        </div>

        <div class="gr-block" data-growth-measure="commands">
          <h4>Commands by kind</h4>
          @if (commands().length) {
            <ul class="lf-bars" aria-label="Successful commands by kind">
              @for (row of commands(); track row.key) {
                <li class="lf-bars__row" [attr.data-growth-command-kind]="row.key">
                  <span class="lf-bars__name">{{ row.label }}</span>
                  <span class="lf-bars__value">{{ num(row.count) }}<small>{{ row.share }}</small></span>
                  <span class="lf-bar" aria-hidden="true"><span [style.width.%]="row.width"></span></span>
                </li>
              }
            </ul>
          } @else {
            <p class="gr-meta">No command kinds reported in this period.</p>
          }
          <dl class="lf-dl">
            <div>
              <dt>Overlays connected</dt>
              <dd>{{ seconds(m.overlay_seconds) }}</dd>
            </div>
            <div>
              <dt>Stream time seen</dt>
              <dd>{{ seconds(m.stream_seconds) }}</dd>
            </div>
          </dl>
        </div>
      </div>
      <p class="gr-meta">
        Totals come only from events that carried these details; earlier events didn't, so a zero can't prove nothing happened. Overlay time can
        include time off stream. Billing stays the source of truth for credits.
      </p>
    </section>

    <section class="lf-tile lf-tile--flush gr-tile gr-tile--flush" aria-labelledby="gr-moderation-title" data-growth-moderation>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="gr-moderation-title"><app-icon name="shield" />Chat protection by category</h3>
        <span class="lf-chip lf-chip--muted">{{ periodChip() }}</span>
      </div>
      @if (categories().length) {
        <p class="gr-pad gr-mod-total" data-growth-moderation-total>
          {{ plural(moderationTotal(), 'action') }} applied; {{ automaticShare() }} automatic.
        </p>
        <ul class="lf-bars" aria-label="Applied actions by category">
          @for (row of categories(); track row.key) {
            <li class="lf-bars__row" [attr.data-growth-moderation-reason]="row.key">
              <span class="lf-bars__name">{{ row.label }}<small>{{ row.detail }}</small></span>
              <span class="lf-bars__value">{{ num(row.count) }}<small>{{ row.share }}</small></span>
              <span class="lf-bar" aria-hidden="true"><span [style.width.%]="row.width"></span></span>
            </li>
          }
        </ul>
      } @else {
        <div class="gr-pad">
          <p class="gr-empty" data-growth-moderation-empty>
            <app-icon name="info" /><span>No chat protection actions recorded in this period. Only actions that took effect are counted.</span>
          </p>
        </div>
      }
      <p class="gr-pad gr-meta">Counts are actions, not people: they can't tell how many accounts were involved or prove an account is a bot.</p>
    </section>
  `,
  host: { class: 'gr-measures' },
})
export class GrowthMeasuresComponent {
  readonly measurements = input.required<Measurements>();
  readonly periodChip = input('30 days');

  readonly num = formatNumber;
  readonly plural = plural;
  readonly seconds = formatSeconds;
  readonly credits = (value: number) => formatCredits(value);
  readonly value = formatCreditValue;

  readonly voices = computed(() => split(this.measurements().tts_by_tier, voiceTierLabel));
  readonly commands = computed(() => split(this.measurements().commands_by_kind, commandKindLabel));

  readonly moderationTotal = computed(() => sum(this.measurements().moderation.map((row) => row.count)));

  readonly automaticShare = computed(() => {
    const rows = this.measurements().moderation;
    return shareOf(sum(rows.filter((row) => row.initiator === 'automatic').map((row) => row.count)), this.moderationTotal());
  });

  /** One row per category (reason), largest first, with its actions and who started them underneath. */
  readonly categories = computed(() => {
    const total = this.moderationTotal();
    const byReason = new Map<string, { count: number; actions: Map<string, number>; manual: number }>();
    for (const row of this.measurements().moderation) {
      if (!(row.count > 0)) continue;
      const entry = byReason.get(row.reason) ?? { count: 0, actions: new Map<string, number>(), manual: 0 };
      entry.count += row.count;
      entry.actions.set(row.action, (entry.actions.get(row.action) ?? 0) + row.count);
      if (row.initiator === 'manual') entry.manual += row.count;
      byReason.set(row.reason, entry);
    }
    const top = Math.max(1, ...[...byReason.values()].map((entry) => entry.count));
    return [...byReason.entries()]
      .sort(([, a], [, b]) => b.count - a.count)
      .map(([key, entry]) => {
        const actions = [...entry.actions.entries()].sort(([, a], [, b]) => b - a).map(([action, count]) => actionLabel(action, count));
        const who = entry.manual ? (entry.manual === entry.count ? 'all manual' : `${formatNumber(entry.manual)} manual`) : 'all automatic';
        return {
          key: key || 'unknown',
          label: reasonLabel(key),
          count: entry.count,
          share: shareOf(entry.count, total),
          width: barWidth(entry.count, top),
          detail: `${actions.join(' · ')} · ${who}`,
        };
      });
  });
}
