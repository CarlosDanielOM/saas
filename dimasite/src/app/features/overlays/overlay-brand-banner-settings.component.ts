import { ChangeDetectionStrategy, Component, computed, inject, input, output, signal } from '@angular/core';
import { LanguageService } from '../../services/language.service';
import { OverlayBrandBannerComponent } from './overlay-brand-banner.component';
import { bannerPreviewMoves, bannerSpec } from './overlay-brand-banner-layout';
import { BRAND_BANNER_DESIGNS } from './overlay-widget-contract.generated';
import type { OverlayWidget } from './overlay-model.generated';
import type { WidgetSettingsContext } from './overlay-widget-module';

/**
 * The DomDimaBot banner's only choice: which of the eight designs. Radio cards with the real banner pages as thumbnails,
 * standing still until pointed at or focused, so the picker adds no steady work beside the canvas. The editor refits the
 * layer to the new design (placeBrandBanner).
 */
@Component({
  selector: 'app-overlay-brand-banner-settings',
  imports: [OverlayBrandBannerComponent],
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `<fieldset>
    <legend>{{ t('bannerDesign') }}</legend>
    <div class="designs">
      @for (design of designs; track design) {
        <label class="design" [attr.data-design]="design" (pointerenter)="active.set(design)" (pointerleave)="active.set('')">
          <input type="radio" [name]="'banner-design-' + context().widget.id" [value]="design" [checked]="design === selected()" (change)="pick(design)" (focus)="active.set(design)" (blur)="active.set('')" />
          <span class="design__art" aria-hidden="true"><app-overlay-brand-banner [design]="design" [motion]="active() === design && !still" /></span>
          <span class="design__name">{{ t('bannerDesign_' + design) }}</span>
        </label>
      }
    </div>
  </fieldset>
  <button type="button" class="motion" data-banner-motion (click)="previewChange.emit(moves() ? 'paused' : 'moving')">{{ t(moves() ? 'bannerPause' : 'bannerPlay') }}</button>`,
  // Tokens come from the Studio editor (light and dark). The art always sits on a dark tile, like most streams.
  styles: `
    :host { display:block; min-width:0; color:var(--fg) }
    fieldset { min-width:0; margin:0; padding:0; border:0 }
    legend { padding:0 0 .45rem; color:var(--muted); font-size:.8rem; font-weight:700 }
    .designs { display:grid; grid-template-columns:repeat(2,minmax(0,1fr)); gap:.5rem }
    .design { position:relative; display:grid; gap:.35rem; min-width:0; padding:.35rem .35rem .5rem; border:1px solid var(--btn-border); border-radius:.9rem; background:var(--btn); cursor:pointer }
    .design:hover { border-color:color-mix(in srgb, var(--accent) 45%, transparent) }
    .design:has(input:checked) { border-color:var(--accent); background:var(--accent-soft); box-shadow:inset 0 0 0 1px var(--accent) }
    .design:has(input:focus-visible) { outline:2px solid var(--accent); outline-offset:2px }
    input { position:absolute; inset:0; z-index:1; width:100%; height:100%; margin:0; opacity:0; cursor:pointer }
    .design__art { display:block; height:4.25rem; padding:.3rem; border-radius:.6rem; background:#13161e; overflow:hidden }
    .motion { min-height:44px; margin-top:.6rem; padding:.5rem 1rem; border:1px solid var(--btn-border); border-radius:999px; color:var(--fg); background:var(--btn); font:inherit; font-size:.82rem; font-weight:750; cursor:pointer }
    .motion:focus-visible { outline:2px solid var(--accent); outline-offset:2px }
    .design__name { padding:0 .25rem; overflow-wrap:anywhere; color:var(--fg); font-size:.78rem; font-weight:750; line-height:1.25; text-align:center }
  `
})
export class OverlayBrandBannerSettingsComponent {
  readonly context = input.required<WidgetSettingsContext>();
  readonly configChange = output<Partial<OverlayWidget>>();
  readonly previewChange = output<string>();
  private readonly language = inject(LanguageService);
  readonly designs = BRAND_BANNER_DESIGNS;
  readonly selected = computed(() => bannerSpec(this.context().widget).id);
  /** Whether the banner on the Studio canvas is playing. OBS is never paused. */
  readonly moves = computed(() => bannerPreviewMoves(this.context().previewFixture));
  /** The card under the pointer or the keyboard focus: the only one that moves. */
  readonly active = signal('');
  readonly still = matchMedia('(prefers-reduced-motion: reduce)').matches;
  t(key: string): string { return this.language.translate('overlayStudio.' + key); }
  pick(design: string): void { if (design !== this.selected()) this.configChange.emit({ config: { design } }); }
}
