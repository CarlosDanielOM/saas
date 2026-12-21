import { NgOptimizedImage } from '@angular/common';
import { ChangeDetectionStrategy, Component, input } from '@angular/core';

// The colour robot reads on light and dark, so one mark serves both themes and loads eagerly
// (it is always visible). The wordmark has a light and a dark copy and CSS hides one of them:
// lazy images that are display:none are never fetched, so a visitor downloads only the copy
// their theme shows. Hosted PNGs in /assets/brand stay for emails and demo videos.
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
        ngSrc="/assets/brand/mark.svg"
        width="137"
        height="120"
        alt=""
        loading="eager"
        class="lf-brand-logo__mark"
      />
      @if (!compact()) {
        <img
          ngSrc="/assets/brand/wordmark-on-light.svg"
          width="781"
          height="148"
          alt=""
          class="lf-brand-logo__word lf-brand-logo__on-light"
        />
        <img
          ngSrc="/assets/brand/wordmark-on-dark.svg"
          width="781"
          height="148"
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
