import { ChangeDetectionStrategy, Component, ViewEncapsulation } from '@angular/core';

/**
 * Style carrier for the rules that used to sit in the global stylesheet but only the landing
 * mocks use. Never rendered: each mock loads it with `usePageStyles(LandingMocksStylesComponent)`.
 */
@Component({
  selector: 'app-landing-mocks-styles',
  template: '',
  styleUrl: './landing-mocks-styles.css',
  encapsulation: ViewEncapsulation.None,
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class LandingMocksStylesComponent {}
