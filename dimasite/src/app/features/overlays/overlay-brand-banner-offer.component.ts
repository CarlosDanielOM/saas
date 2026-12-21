import { ChangeDetectionStrategy, Component, computed, effect, inject, input, output, signal } from '@angular/core';
import { LanguageService } from '../../services/language.service';
import { ThrottleClickDirective } from '../../shared/directives/throttle-click.directive';
import { OverlayApi, type BrandBannerStatus } from './overlay-api.service';
import { brandBannerSceneCheck } from './overlay-widget-contract.generated';
import type { OverlayScene } from './overlay-model.generated';

const POLL_MS = 15_000;
type Tone = 'on' | 'ready' | 'todo' | 'wait';

/**
 * The offer behind the DomDimaBot banner: "Show our logo, get 10% off AI credits". Without the banner in this overlay it
 * offers to add it; with it, it says whether the discount runs now or the one thing to do next, from what the editor
 * knows first (the draft, unpublished changes) and then from the API's check of the OBS sources, every 15 s while shown.
 */
@Component({
  selector: 'app-overlay-brand-banner-offer',
  imports: [ThrottleClickDirective],
  changeDetection: ChangeDetectionStrategy.OnPush,
  host: { '(document:visibilitychange)': 'pageVisible.set(!hidden())' },
  template: `<section class="offer" [attr.aria-label]="t('bannerOfferTitle')">
    <h3>{{ t('bannerOfferTitle') }}</h3>
    @if (!hasBanner()) {
      <p>{{ t('bannerOfferIntro') }}</p>
      <button type="button" class="offer__btn" data-banner-add (click)="add.emit()">{{ t('bannerAdd') }}</button>
    } @else {
      <div class="offer__status" role="status" [attr.data-tone]="view().tone" [attr.data-reason]="view().reason">
        <span class="offer__dot" aria-hidden="true"></span>
        <div><strong>{{ t('bannerTone_' + view().tone) }}</strong><p>{{ view().text }}</p></div>
      </div>
      <button type="button" class="offer__btn" data-banner-check (appThrottleClick)="checkNow()">{{ t(checking() ? 'bannerChecking' : 'bannerCheckAgain') }}</button>
    }
    <details>
      <summary>{{ t('bannerHow') }}</summary>
      <ul>@for (line of how; track line) { <li>{{ t('bannerHow_' + line) }}</li> }</ul>
    </details>
  </section>`,
  // Tokens come from the Studio editor (light and dark).
  styles: `
    :host { display:block; min-width:0 }
    .offer { display:grid; gap:.6rem; min-width:0; padding:.85rem; border:1px solid color-mix(in srgb, var(--accent) 35%, transparent); border-radius:1rem; background:var(--accent-soft); color:var(--fg) }
    h3 { margin:0; font-size:.95rem; font-weight:800; line-height:1.3 }
    p { margin:0; color:var(--fg); font-size:.82rem; line-height:1.5 }
    .offer__status { display:grid; grid-template-columns:auto minmax(0,1fr); gap:.6rem; --tone:var(--muted) }
    .offer__status[data-tone='on'] { --tone:var(--ok) }
    .offer__status[data-tone='ready'] { --tone:var(--accent) }
    .offer__status[data-tone='todo'] { --tone:var(--warn) }
    .offer__status strong { color:var(--tone); font-size:.86rem; font-weight:800 }
    .offer__status[data-tone='wait'] strong, .offer__status[data-tone='ready'] strong { color:var(--fg) }
    .offer__dot { width:.6rem; height:.6rem; margin-top:.35rem; border-radius:999px; background:var(--tone) }
    .offer__btn { justify-self:start; min-height:44px; padding:.5rem 1rem; border:1px solid var(--btn-border); border-radius:999px; color:var(--fg); background:var(--tile); font:inherit; font-size:.82rem; font-weight:750; cursor:pointer }
    .offer__btn[data-banner-add] { border-color:#7c3aed; color:#fff; background:#7c3aed }
    .offer__btn[data-banner-add]:hover { background:#6d28d9; border-color:#6d28d9 }
    .offer__btn:focus-visible, summary:focus-visible { outline:2px solid var(--accent); outline-offset:2px }
    summary { display:flex; align-items:center; min-height:44px; color:var(--fg); font-size:.82rem; font-weight:750; cursor:pointer }
    summary::before { content:''; flex:none; width:.4rem; height:.4rem; margin:0 .6rem 0 .2rem; border-right:2px solid currentColor; border-bottom:2px solid currentColor; transform:rotate(-45deg) }
    details[open] > summary::before { transform:rotate(45deg) }
    summary::-webkit-details-marker { display:none }
    ul { display:grid; gap:.4rem; margin:0; padding:0 0 .2rem 1.1rem; list-style:disc }
    li { color:var(--fg); font-size:.8rem; line-height:1.5 }
  `
})
export class OverlayBrandBannerOfferComponent {
  readonly channel = input.required<string>();
  readonly scene = input.required<OverlayScene>();
  /** This overlay has changes OBS doesn't show yet (unsaved or unpublished). */
  readonly pending = input(false);
  /** All overlays, to name the one that earns the discount when it is another. */
  readonly scenes = input<readonly OverlayScene[]>([]);
  readonly add = output<void>();
  private readonly api = inject(OverlayApi);
  private readonly language = inject(LanguageService);
  readonly how = ['check', 'move', 'round', 'scenes'] as const;
  readonly status = signal<BrandBannerStatus | null>(null);
  readonly failed = signal(false);
  /** A check the streamer asked for is running (the automatic ones stay silent; the button never loses focus). */
  readonly checking = signal(false);
  private readonly tick = signal(0);
  readonly pageVisible = signal(!this.hidden());
  private readonly draft = computed(() => brandBannerSceneCheck(this.scene()).issue);
  readonly hasBanner = computed(() => this.draft() !== 'no-banner');
  private readonly sceneId = computed(() => this.scene().id);
  /** What to say, first match wins: running now, the draft's own problem, not in OBS yet, then the API's answer. */
  readonly view = computed((): { tone: Tone; reason: string; text: string } => {
    const status = this.status(), draft = this.draft(), size = { width: this.scene().width, height: this.scene().height };
    if (status?.verified) {
      const time = new Date(status.since ?? status.checkedAt).toLocaleTimeString(this.language.currentLanguage(), { hour: 'numeric', minute: '2-digit' });
      const other = status.sceneId !== this.sceneId() ? this.scenes().find(scene => scene.id === status.sceneId)?.name : undefined;
      return { tone: 'on', reason: 'verified', text: other ? this.t('bannerOnOther', { name: other, time }) : this.t('bannerOn', { time }) };
    }
    if (draft && draft !== 'no-banner') return { tone: 'todo', reason: draft, text: this.t('bannerReason_' + draft, size) };
    if (this.pending()) return { tone: 'todo', reason: 'not-published', text: this.t('bannerReason_not-published') };
    if (this.failed()) return { tone: 'wait', reason: 'failed', text: this.t('bannerCheckFailed') };
    if (!status) return { tone: 'wait', reason: 'checking', text: this.t('bannerReason_checking') };
    // The API still answers for the copy before the last save or publish: OBS is catching up.
    const reason = status.reason === 'no-banner' ? 'no-report' : status.reason ?? 'next-check';
    const tone: Tone = reason === 'stream-offline' || reason === 'next-check' ? 'ready' : reason === 'updating' || reason === 'no-report' ? 'wait' : 'todo';
    return { tone, reason, text: this.t('bannerReason_' + reason, size) };
  });
  constructor() {
    // Another overlay or a publish asks again at once; hidden pages and overlays without the banner ask nothing.
    effect(onCleanup => {
      const channel = this.channel(), scene = this.sceneId(); this.tick(); this.pending();
      if (!channel || !this.hasBanner() || !this.pageVisible()) { this.checking.set(false); return; }
      let current = true, timer: ReturnType<typeof setTimeout> | undefined;
      // A failed check forgets the last answer: the card never says the discount is on without knowing it.
      void this.api.brandBanner(channel, scene).then(status => {
        if (typeof status?.verified !== 'boolean') throw new Error('Invalid banner status');
        if (current) { this.status.set(status); this.failed.set(false); }
      }).catch(() => { if (current) { this.status.set(null); this.failed.set(true); } }).finally(() => {
        if (current) { this.checking.set(false); timer = setTimeout(() => this.refresh(), POLL_MS); }
      });
      onCleanup(() => { current = false; clearTimeout(timer); });
    });
    // An answer about one overlay never speaks for another.
    effect(() => { this.sceneId(); this.status.set(null); this.failed.set(false); });
  }
  hidden(): boolean { return document.visibilityState === 'hidden'; }
  private refresh(): void { this.tick.update(n => n + 1); }
  checkNow(): void { this.checking.set(true); this.refresh(); }
  t(key: string, params?: Record<string, string | number>): string { return this.language.translate('overlayStudio.' + key, params); }
}
