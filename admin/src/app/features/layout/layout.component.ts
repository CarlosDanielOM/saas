import { ChangeDetectionStrategy, Component, DestroyRef, inject, signal } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { NavigationCancel, NavigationEnd, NavigationError, NavigationStart, Router, RouterOutlet } from '@angular/router';

import { NavbarComponent } from '../../shared/navbar/navbar.component';

/** Only page changes slower than this show the loading line, so quick ones (filters in the URL) never flicker. */
const PROGRESS_DELAY_MS = 150;

@Component({
  selector: 'app-layout',
  templateUrl: './layout.component.html',
  styleUrl: './layout.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [NavbarComponent, RouterOutlet],
})
export class LayoutComponent {
  /** True while a page is still loading (a lazy page's code on a slow connection). */
  readonly navigating = signal(false);

  constructor() {
    let timer: ReturnType<typeof setTimeout> | null = null;
    const stop = () => {
      if (timer) clearTimeout(timer);
      timer = null;
      this.navigating.set(false);
    };
    inject(Router)
      .events.pipe(takeUntilDestroyed())
      .subscribe((event) => {
        if (event instanceof NavigationStart) {
          if (timer) clearTimeout(timer);
          timer = setTimeout(() => this.navigating.set(true), PROGRESS_DELAY_MS);
        } else if (event instanceof NavigationEnd || event instanceof NavigationCancel || event instanceof NavigationError) {
          stop();
        }
      });
    inject(DestroyRef).onDestroy(stop);
  }
}
