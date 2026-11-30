import { NgOptimizedImage } from '@angular/common';
import { ChangeDetectionStrategy, Component, input } from '@angular/core';

// No `priority`: each picture has a light and a dark copy and CSS hides one of them.
// Lazy images that are display:none are never fetched, so a visitor downloads only the
// copy their theme shows (preloading all four cost ~77 KB at high priority).
@Component({
  selector: 'app-brand-logo',
  imports: [NgOptimizedImage],
  styleUrl: './brand-logo.component.css',
  template: `
    <span
      class="lf-brand-logo"
      [class.lf-brand-logo--compact]="compact()"
    >
      @if (pulse()) {
        <span class="lf-brand-logo__live" aria-hidden="true"></span>
      }
      <img
        ngSrc="/assets/brand/mark-on-light.png"
        width="36"
        height="39"
        alt=""
        class="lf-brand-logo__mark lf-brand-logo__on-light"
      />
      <img
        ngSrc="/assets/brand/mark-on-dark.png"
        width="36"
        height="39"
        alt=""
        class="lf-brand-logo__mark lf-brand-logo__on-dark"
      />
      @if (!compact()) {
        <img
          ngSrc="/assets/brand/wordmark-on-light.png"
          width="134"
          height="40"
          alt=""
          class="lf-brand-logo__word lf-brand-logo__on-light"
        />
        <img
          ngSrc="/assets/brand/wordmark-on-dark.png"
          width="134"
          height="40"
          alt=""
          class="lf-brand-logo__word lf-brand-logo__on-dark"
        />
      }
    </span>
  `,
  changeDetection: ChangeDetectionStrategy.OnPush
})
export class BrandLogoComponent {
  pulse = input(true);
  compact = input(false);
}
