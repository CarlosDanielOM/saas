import { ChangeDetectionStrategy, Component, computed, inject, input, output, signal } from '@angular/core';
import { LanguageService } from '../../services/language.service';
import type { AlertEvent, AlertVariant } from './overlay-model.generated';
/**
 * Sub and counted-event variants of an alert design (raids, watch streaks, mod anniversaries): one vertical list
 * (Default, each variant, Add), then the open variant's settings. A count rule is at least N, exactly N, or from N to M,
 * stored as `min`/`max` (no max, max = min, max > min).
 */
type RuleMode = 'atLeast' | 'exactly' | 'between';
@Component({
  selector: 'app-overlay-variants', changeDetection: ChangeDetectionStrategy.OnPush,
  template: `<section class="variants" [attr.aria-label]="t('variants')">
    <div class="v-head">
      <h3 class="v-title">{{ t(title()) }}</h3>
      <p>{{ t('variantHint') }}</p>
    </div>
    <div class="tabs v-list" role="group" [attr.aria-label]="t('variants')">
      <button type="button" class="v-row" [attr.aria-pressed]="!selected()" (click)="selectedChange.emit(null)"><span class="v-name">{{ t('defaultVariant') }}</span></button>
      @for (variant of variants(); track variant.id) {
        <button type="button" class="v-row" [class.v-row--off]="!variant.enabled" [attr.aria-pressed]="selected() === variant.id" (click)="selectedChange.emit(variant.id)">
          <span class="v-name">{{ variant.name }}</span>@if (kind() !== 'sub' && variant.min !== undefined) { <span class="v-chip v-chip--rule">{{ ruleChip(variant) }}</span> }@if (!variant.enabled) { <span class="v-chip">{{ t('variantOff') }}</span> }
        </button>
      }
    </div>
    <button type="button" class="v-add" [disabled]="variants().length >= 10" (click)="added.emit()">{{ t('addVariant') }}</button>
    @if (current(); as variant) {
      <div class="v-form">
        <label>{{ t('variantName') }}<input maxlength="80" [value]="variant.name" (change)="name($event)" /></label>
        @if (kind() === 'sub') {
          <label>{{ t('subTier') }}<select [value]="variant.gift ? 'gift' : variant.tier" (change)="tier($event)">@for (tier of ['1000','2000','3000','gift']; track tier) { <option [value]="tier" [selected]="(variant.gift ? 'gift' : variant.tier) === tier">{{ t('tier_' + tier) }}</option> }</select></label>
        } @else {
          <fieldset class="v-rule">
            <legend>{{ t('playsWhen') }}</legend>
            <div class="v-seg" role="group" [attr.aria-label]="t('playsWhen')">
              @for (mode of modes; track mode) { <button type="button" [attr.aria-pressed]="ruleMode() === mode" (click)="setMode(mode)">{{ t('rule_' + mode) }}</button> }
            </div>
            <div class="v-range" [class.v-range--one]="ruleMode() !== 'between'">
              <label>{{ ruleMode() === 'between' ? t('fromAmount') : t(countLabel()) }}<input type="number" inputmode="numeric" min="0" max="1000000000" step="1" [value]="variant.min ?? 0" (change)="amount('min', $event)" /></label>
              @if (ruleMode() === 'between') { <label>{{ t('toAmount') }}<input type="number" inputmode="numeric" [min]="variant.min ?? 0" max="1000000000" step="1" [value]="variant.max ?? ''" (change)="amount('max', $event)" /></label> }
            </div>
            <p class="v-summary">{{ ruleSummary() }}</p>
          </fieldset>
        }
        <label class="switch"><input type="checkbox" role="switch" [checked]="variant.enabled" (change)="changed.emit({enabled: !variant.enabled})" /><span class="switch__track" aria-hidden="true"></span>{{ t('variantEnabled') }}</label>
        @if (variants().length > 1) {
          <div class="v-move">
            <button type="button" [disabled]="index() === 0" (click)="moved.emit(-1)">{{ t('higherPriority') }}</button>
            <button type="button" [disabled]="index() === variants().length - 1" (click)="moved.emit(1)">{{ t('lowerPriority') }}</button>
          </div>
        }
        <button type="button" class="danger" (click)="removed.emit()">{{ t('removeVariant') }}</button>
      </div>
    }
  </section>`, styleUrls: ['./overlay-design-controls.css', './overlay-variants.component.css']
})
export class OverlayVariantsComponent {
  readonly variants = input<AlertVariant[]>([]);
  readonly kind = input.required<AlertEvent>();
  readonly selected = input<string | null>(null);
  readonly selectedChange = output<string | null>();
  readonly added = output<void>(); readonly removed = output<void>(); readonly moved = output<-1 | 1>();
  readonly changed = output<Partial<AlertVariant>>();
  readonly index = computed(() => this.variants().findIndex(v => v.id === this.selected()));
  readonly current = computed(() => this.variants()[this.index()]);
  readonly title = computed(() => ({ sub: 'variantsTitleSub', raid: 'variantsTitleRaid', streak: 'variantsTitleStreak', modiversary: 'variantsTitleModiversary' } as Partial<Record<AlertEvent, string>>)[this.kind()] ?? 'variants');
  readonly modes: RuleMode[] = ['atLeast', 'exactly', 'between'];
  /** The rule picked for a look in this session: Between stays Between while From and To are edited, even when they meet. */
  private readonly picked = signal<{ id: string; mode: RuleMode } | null>(null);
  readonly ruleMode = computed((): RuleMode => {
    const v = this.current(); if (!v || v.max === undefined) return 'atLeast';
    const picked = this.picked();
    return picked?.id === v.id && picked.mode === 'between' ? 'between' : v.max === v.min ? 'exactly' : 'between';
  });
  readonly countLabel = computed(() => ({ raid: 'countRaid', streak: 'countStreak', modiversary: 'countModiversary' } as Partial<Record<AlertEvent, string>>)[this.kind()] ?? 'sampleAmount');
  readonly ruleSummary = computed(() => {
    const v = this.current(); if (!v) return '';
    return this.t('ruleSummary_' + this.ruleMode(), { min: v.min ?? 0, max: v.max ?? '', unit: this.t('ruleUnit_' + this.kind()) });
  });
  private readonly language = inject(LanguageService);
  t(key: string, params?: Record<string, string | number>) { return this.language.translate('overlayStudio.' + key, params); }
  /** The rule in the list row: 10+, 7 or 3–9. */
  ruleChip(v: AlertVariant): string { const min = v.min ?? 0; return v.max === undefined ? `${min}+` : v.max === min ? `${min}` : `${min}–${v.max}`; }
  setMode(mode: RuleMode): void {
    const v = this.current(); if (!v || mode === this.ruleMode()) return;
    const min = v.min ?? 0;
    this.picked.set({ id: v.id, mode });
    this.changed.emit(mode === 'atLeast' ? {max: undefined} : mode === 'exactly' ? {max: min} : {max: Math.min(1000000000, Math.max(min + 10, v.max ?? 0))});
  }
  name(event: Event) { const input = event.target as HTMLInputElement, value = input.value.trim(); if (value) this.changed.emit({name: value}); else input.value = this.current()?.name ?? ''; }
  /** A tier, or `gift`: a look for every gifted sub (whatever its tier), which plays before the tier looks. */
  tier(event: Event) { const value = (event.target as HTMLSelectElement).value; this.changed.emit(value === 'gift' ? {gift: true, tier: undefined} : {tier: value as AlertVariant['tier'], gift: undefined}); }
  /** Exactly N moves both ends; a From above To moves To up with it (Between stays open); an empty field keeps its value. */
  amount(key: 'min' | 'max', event: Event) {
    const input = event.target as HTMLInputElement, v = this.current(); if (!v) return;
    const n = Number(input.value);
    if (input.value === '' || !Number.isFinite(n)) { input.value = String(key === 'min' ? v.min ?? 0 : v.max ?? ''); return; }
    const mode = this.ruleMode(), amount = Math.max(0, Math.min(1000000000, Math.round(n)));
    // Between stays Between while its ends meet (also for a look saved as a range before this edit).
    if (mode === 'between') this.picked.set({ id: v.id, mode });
    const change: Partial<AlertVariant> = key === 'min'
      ? mode === 'exactly' ? {min: amount, max: amount} : {min: amount, ...(v.max !== undefined && v.max < amount ? {max: amount} : {})}
      : {max: Math.max(v.min ?? 0, amount)};
    // A clamped value (below 0, above To's floor) shows what was kept, even when the stored value did not change.
    input.value = String(key === 'min' ? change.min : change.max);
    this.changed.emit(change);
  }
}
