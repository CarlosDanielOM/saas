import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { formatNumber } from '../../shared/format';
import { type ReturnWindow, rate } from './growth-model';

export interface Checkpoint {
  key: string;
  label: string;
  window: ReturnWindow | null | undefined;
}

/**
 * Return checkpoints after signup (day 1, 7, 30, 90) as columns. A column is filled only when someone
 * is eligible; otherwise it stays an outline that says so, never a 0%.
 */
@Component({
  selector: 'app-growth-checkpoints',
  changeDetection: ChangeDetectionStrategy.OnPush,
  styleUrls: ['./growth-shared.css'],
  styles: `
    .gr-cp {
      display: grid;
      grid-auto-columns: minmax(0, 1fr);
      grid-auto-flow: column;
      gap: 0.5rem;
      margin: 0;
      padding: 0;
      list-style: none;
    }
    .gr-cp__col {
      display: grid;
      grid-template-rows: auto 6.5rem auto auto;
      justify-items: center;
      gap: 0.3rem;
      min-width: 0;
      text-align: center;
    }
    .gr-cp__rate {
      font-size: 1.05rem;
      font-weight: 800;
      letter-spacing: -0.02em;
    }
    .gr-cp__track {
      position: relative;
      display: block;
      width: min(100%, 3.25rem);
      height: 100%;
      overflow: hidden;
      border-radius: 6px;
      background: var(--tile-2);
      box-shadow: inset 0 0 0 1px var(--line);
    }
    .gr-cp__fill {
      position: absolute;
      inset: auto 0 0;
      border-radius: 4px 4px 0 0;
      background: var(--accent);
    }
    .is-empty .gr-cp__track {
      background: transparent;
      box-shadow: none;
      border: 1px dashed var(--line-strong);
    }
    .is-empty .gr-cp__rate {
      color: var(--muted);
    }
    .gr-cp__day {
      font-size: 0.82rem;
      font-weight: 750;
    }
    .gr-cp__meta {
      color: var(--muted);
      font-size: 0.74rem;
      line-height: 1.3;
      overflow-wrap: anywhere;
    }
  `,
  template: `
    <ol class="gr-cp" [attr.aria-label]="label()">
      @for (c of columns(); track c.key) {
        <li class="gr-cp__col" [class.is-empty]="c.empty" [attr.data-checkpoint]="c.key">
          <span class="gr-cp__rate">{{ c.rate }}</span>
          <span class="gr-cp__track" aria-hidden="true">
            @if (!c.empty) {
              <span class="gr-cp__fill" [style.height.%]="c.height"></span>
            }
          </span>
          <span class="gr-cp__day">{{ c.label }}</span>
          <span class="gr-cp__meta">{{ c.meta }}</span>
        </li>
      }
    </ol>
  `,
})
export class GrowthCheckpointsComponent {
  readonly checkpoints = input.required<Checkpoint[]>();
  readonly label = input('Return checkpoints');

  readonly columns = computed(() =>
    this.checkpoints().map((c) => {
      const w = c.window;
      const waiting = w?.incomplete ?? 0;
      const measured = w && w.eligible > 0 && typeof w.rate === 'number' ? { returned: w.returned, eligible: w.eligible, rate: w.rate } : null;
      const share = measured ? measured.rate * 100 : 0;
      const parts = [measured ? `${formatNumber(measured.returned)} of ${formatNumber(measured.eligible)} back` : 'Nobody eligible yet'];
      if (waiting > 0) parts.push(`${formatNumber(waiting)} still waiting`);
      return {
        key: c.key,
        label: c.label,
        empty: !measured,
        rate: measured ? rate(measured.rate) : '—',
        height: share > 0 ? Math.max(3, share) : 0,
        meta: parts.join(' · '),
      };
    }),
  );
}
