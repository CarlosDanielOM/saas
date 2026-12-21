import {
  ChangeDetectionStrategy,
  Component,
  ElementRef,
  HostListener,
  computed,
  inject,
  signal,
  viewChild,
} from '@angular/core';
import { NavigationEnd, Router, RouterLink } from '@angular/router';
import { toSignal } from '@angular/core/rxjs-interop';
import { filter, map } from 'rxjs';
import { SessionAuthService } from '../../services/session-auth.service';
import { ThemeService } from '../../services/theme.service';
import { IconComponent } from '../icon/icon.component';
import { isAdmin } from '../../config/admin-whitelist';

@Component({
  selector: 'app-navbar',
  templateUrl: './navbar.component.html',
  styleUrl: './navbar.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, IconComponent],
})
export class NavbarComponent {
  skipToContent(event: MouseEvent): void {
    // The document base points to /, so following a bare fragment would leave this report.
    event.preventDefault();
    const main = document.getElementById('main-content');
    main?.focus({ preventScroll: true });
    main?.scrollIntoView({ block: 'start' });
  }

  private readonly router = inject(Router);
  private readonly sessionAuth = inject(SessionAuthService);
  readonly theme = inject(ThemeService);
  readonly user = computed(() => this.sessionAuth.getSessionSnapshot()?.twitchUser);
  readonly admin = computed(() => isAdmin(this.user()?.id || ''));
  readonly home = computed(() => this.admin() ? '/dashboard' : '/observability');
  readonly accountOpen = signal(false);
  private readonly accountTrigger = viewChild<ElementRef<HTMLButtonElement>>('accountTrigger');
  private readonly currentPath = toSignal(
    this.router.events.pipe(
      filter((event): event is NavigationEnd => event instanceof NavigationEnd),
      map((event) => event.urlAfterRedirects.split('?')[0]),
    ),
    { initialValue: this.router.url.split('?')[0] },
  );
  isActive(route: string): boolean {
    const path = this.currentPath();
    switch (route) {
      case '/dashboard':
        // The Overview tab covers all four owner reports (Overview, Growth, Commercial, Insights) and Growth's engagement,
        // creator list, creator health and timelines. Replays are reached from Activity.
        return [
          '/dashboard',
          '/analytics',
          '/growth',
          '/engagement',
          '/creators',
          '/creator-health',
          '/creator-timeline',
          '/commercial',
          '/insights',
        ].some((report) => path === report || path.startsWith(`${report}/`));
      case '/activity':
        return path === '/activity' || path === '/replays';
      case '/ai':
        return path === '/ai' || path.startsWith('/ai/') || path === '/moderation-review' || path === '/assistant-refusals' || path === '/logo-banners';
      case '/users':
        return path === '/users' || path.startsWith('/channels/');
      default:
        return path === route;
    }
  }

  // Five tabs fit a 320px phone with readable labels. Rarely used tools live in the account menu.
  readonly navItems = computed(() => this.admin() ? [
    { label: 'Overview', route: '/dashboard', icon: 'overview' },
    { label: 'Activity', route: '/activity', icon: 'pulse' },
    { label: 'AI', route: '/ai', icon: 'sparkles' },
    { label: 'Users', route: '/users', icon: 'users' },
    { label: 'System', route: '/observability', icon: 'chart' },
  ] : [{ label: 'Analytics', route: '/observability', icon: 'chart' }]);
  closeAccount(): void {
    this.accountOpen.set(false);
  }
  /** Escape closes the menu and puts focus back on its button, so keyboard users don't lose their place. */
  @HostListener('document:keydown.escape') onEscape(): void {
    if (!this.accountOpen()) return;
    this.accountOpen.set(false);
    this.accountTrigger()?.nativeElement.focus();
  }
  logout(): void {
    this.sessionAuth.clearSession();
    void this.router.navigate(['/login']);
  }
}
