import { ChangeDetectionStrategy, Component, DestroyRef, ElementRef, effect, inject, input } from '@angular/core';

type BannerArt = typeof import('./brand-banner-art.generated');
let art: Promise<BannerArt> | undefined;
/** The banner pages load once per page, in their own chunk (about 150 KB before compression), when a banner first shows. */
export const loadBannerArt = (): Promise<BannerArt> => art ??= import('./brand-banner-art.generated').catch(error => { art = undefined; throw error; });

/**
 * One DomDimaBot logo banner (a `brand-banner` layer, or a design thumbnail in the Studio): the banner's own page
 * (marketing/widgets/logo-banners) in a sandboxed frame, scripts only and an opaque origin, sized to its box; the page
 * scales its design stage to fit. The Studio and OBS draw the same page.
 *
 * The frame carries `data-loaded="true"` once its document loaded, which the OBS page reports (overlay-runtime). With
 * `motion` off the banner stops on its first frame (the pages listen for `{ dmMotion }`).
 */
@Component({
  selector: 'app-overlay-brand-banner',
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: '',
  host: { '[attr.data-design]': 'design()' },
  styles: `:host { position:relative; display:block; width:100%; height:100%; pointer-events:none }`
})
export class OverlayBrandBannerComponent {
  readonly design = input.required<string>();
  readonly motion = input(true);
  private readonly host = inject<ElementRef<HTMLElement>>(ElementRef).nativeElement;
  private frame: HTMLIFrameElement | null = null;
  constructor() {
    effect(onCleanup => {
      const design = this.design();
      let current = true;
      onCleanup(() => { current = false; });
      void loadBannerArt().then(module => {
        const page = module.BANNER_PAGES[design];
        if (!current || !page) return;
        this.frame?.remove();
        const frame = document.createElement('iframe');
        frame.setAttribute('sandbox', 'allow-scripts');
        frame.setAttribute('referrerpolicy', 'no-referrer');
        frame.setAttribute('aria-hidden', 'true');
        frame.setAttribute('title', 'DomDimaBot');
        frame.tabIndex = -1;
        // A frame whose colour scheme differs from the page's gets an opaque backdrop: `normal` keeps it see-through.
        frame.style.cssText = 'position:absolute;inset:0;display:block;width:100%;height:100%;border:0;background:transparent;color-scheme:normal';
        frame.addEventListener('load', () => { frame.dataset['loaded'] = 'true'; if (!this.motion()) this.post(frame, false); });
        frame.srcdoc = page[0] + module.BANNER_DEFS + page[1];
        this.host.append(frame); this.frame = frame;
      }).catch(() => { /* No art: the frame stays missing and the OBS page reports it as not drawn. */ });
    });
    effect(() => { const run = this.motion(); if (this.frame?.dataset['loaded']) this.post(this.frame, run); });
    inject(DestroyRef).onDestroy(() => { this.frame?.remove(); this.frame = null; });
  }
  private post(frame: HTMLIFrameElement, run: boolean): void { frame.contentWindow?.postMessage({ dmMotion: run }, '*'); }
}
