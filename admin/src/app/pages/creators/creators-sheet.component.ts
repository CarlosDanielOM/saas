import { ChangeDetectionStrategy, Component, ElementRef, computed, effect, input, output, viewChild } from '@angular/core';

import type { CreatorPlan, EngagementPlatform } from '../../services/growth-api.service';
import { IconComponent } from '../../shared/icon/icon.component';
import { PLATFORM_LABEL } from '../engagement/engagement-model';
import { BANDS, type CreatorsState, FILTERS, PLAN_LABEL, PLAN_OPTIONS } from './creators-model';

/** "Filters": what to show, module, modules per creator, plan and platform in a bottom sheet. Changes apply at once. */
@Component({
  selector: 'app-creators-sheet',
  template: `
    <dialog class="lf-dialog" #dialog aria-labelledby="cr-sheet-title" (close)="closed.emit()" (click)="backdrop($event)" data-creators-sheet>
      <div class="lf-dialog__head">
        <div>
          <h2 id="cr-sheet-title">Filters</h2>
          <p class="lf-note">Each change applies right away.</p>
        </div>
        <button type="button" class="lf-btn lf-btn--icon lf-btn--ghost cs-x" (click)="close()" aria-label="Close filters"><app-icon name="x" /></button>
      </div>
      <div class="lf-dialog__body">
        <div class="lf-field">
          <label class="lf-label" for="cr-sheet-show">Show</label>
          <select id="cr-sheet-show" class="lf-input" (change)="emit({ filter: $any($event.target).value })" data-creators-show>
            <optgroup label="Creators">
              @for (f of people; track f.key) {
                <option [value]="f.key" [selected]="f.key === state().filter">{{ f.label }}</option>
              }
            </optgroup>
            <optgroup label="Had a stream that was…">
              @for (f of streams; track f.key) {
                <option [value]="f.key" [selected]="f.key === state().filter">{{ f.label }}</option>
              }
            </optgroup>
          </select>
          <p class="lf-hint">{{ hint() }}</p>
        </div>

        <div class="lf-field">
          <label class="lf-label" for="cr-sheet-module">Used this module</label>
          <select id="cr-sheet-module" class="lf-input" (change)="emit({ module: $any($event.target).value || null })" data-creators-module>
            <option value="" [selected]="!state().module">Any module</option>
            @for (m of modules(); track m.key) {
              <option [value]="m.key" [selected]="m.key === state().module">{{ m.label }}</option>
            }
          </select>
        </div>

        <fieldset class="cs-group">
          <legend class="lf-label">Modules per creator</legend>
          <div class="cs-chips">
            <button type="button" class="lf-chip" [attr.aria-pressed]="!state().band" (click)="emit({ band: null })" data-creators-band="any">Any</button>
            @for (b of bands; track b.key) {
              <button type="button" class="lf-chip" [attr.aria-pressed]="state().band === b.key" (click)="emit({ band: b.key })" [attr.data-creators-band]="b.key">
                {{ b.key === 'quiet' ? 'None, seen live' : b.label }}
              </button>
            }
          </div>
        </fieldset>

        <fieldset class="cs-group">
          <legend class="lf-label">Count module uses</legend>
          <div class="cs-chips">
            <button type="button" class="lf-chip" [attr.aria-pressed]="!state().live" (click)="emit({ live: false })" data-creators-use="any">Live or offline</button>
            <button type="button" class="lf-chip" [attr.aria-pressed]="state().live" (click)="emit({ live: true })" [disabled]="!state().module && !state().band" data-creators-use="live">Only during streams</button>
          </div>
          <p class="lf-hint">Applies to the module and modules-per-creator filters.</p>
        </fieldset>

        <fieldset class="cs-group">
          <legend class="lf-label">Plan now</legend>
          <div class="cs-chips">
            <button type="button" class="lf-chip" [attr.aria-pressed]="!state().plan" (click)="emit({ plan: null })" data-creators-plan="any">Any</button>
            @for (p of plans; track p) {
              <button type="button" class="lf-chip" [attr.aria-pressed]="state().plan === p" (click)="emit({ plan: p })" [attr.data-creators-plan]="p">
                {{ planLabel[p] }}
              </button>
            }
          </div>
        </fieldset>

        <fieldset class="cs-group">
          <legend class="lf-label">Has an account on</legend>
          <div class="cs-chips">
            <button type="button" class="lf-chip" [attr.aria-pressed]="!state().platform" (click)="emit({ platform: null })" data-creators-platform="any">Any</button>
            @for (p of platforms; track p) {
              <button type="button" class="lf-chip" [attr.aria-pressed]="state().platform === p" (click)="emit({ platform: p })" [attr.data-creators-platform]="p">
                {{ platformLabel[p] }}
              </button>
            }
          </div>
        </fieldset>
      </div>
      <div class="lf-dialog__foot">
        <button type="button" class="lf-btn" (click)="clear.emit()" [disabled]="!active()" data-creators-sheet-clear>Clear all filters</button>
        <button type="button" class="lf-btn lf-btn--primary" (click)="close()" data-creators-sheet-close>Done</button>
      </div>
    </dialog>
  `,
  styles: [
    `
      .cs-group { display: grid; gap: 0.45rem; margin: 0; padding: 0; border: 0; min-width: 0; }
      .cs-chips { display: flex; flex-wrap: wrap; gap: 0.4rem; }
      .cs-chips .lf-chip { min-width: 2.75rem; min-height: 2.75rem; padding-inline: 0.85rem; font-size: 0.82rem; }
      select.lf-input { min-height: 2.9rem; }
      .lf-dialog__foot .lf-btn, .cs-x { min-height: 2.75rem; min-width: 2.75rem; }
    `,
  ],
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
})
export class CreatorsSheetComponent {
  readonly open = input(false);
  readonly state = input.required<CreatorsState>();
  readonly modules = input<Array<{ key: string; label: string }>>([]);
  /** How many filters besides the default are on, for "Clear all filters". */
  readonly active = input(0);
  readonly changed = output<Partial<CreatorsState>>();
  readonly clear = output<void>();
  readonly closed = output<void>();
  private readonly dialog = viewChild.required<ElementRef<HTMLDialogElement>>('dialog');

  readonly people = FILTERS.filter((f) => f.common);
  readonly streams = FILTERS.filter((f) => !f.common);
  readonly bands = BANDS;
  readonly plans: CreatorPlan[] = PLAN_OPTIONS;
  readonly planLabel = PLAN_LABEL;
  readonly platforms: EngagementPlatform[] = ['twitch', 'kick'];
  readonly platformLabel = PLATFORM_LABEL;
  readonly hint = computed(() => FILTERS.find((f) => f.key === this.state().filter)?.hint ?? '');

  constructor() {
    effect(() => {
      const dialog = this.dialog().nativeElement;
      if (this.open() && !dialog.open) dialog.showModal();
      if (!this.open() && dialog.open) dialog.close();
    });
  }

  emit(state: Partial<CreatorsState>): void {
    this.changed.emit(state);
  }

  close(): void {
    this.dialog().nativeElement.close();
  }

  /** A tap on the dimmed backdrop closes the sheet. */
  backdrop(event: MouseEvent): void {
    if (event.target === this.dialog().nativeElement) this.close();
  }
}
