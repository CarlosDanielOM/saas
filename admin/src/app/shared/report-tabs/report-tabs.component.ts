import { ChangeDetectionStrategy, Component, inject } from '@angular/core';
import { toSignal } from '@angular/core/rxjs-interop';
import { NavigationEnd, Router, RouterLink } from '@angular/router';
import { filter, map } from 'rxjs';

import { IconComponent } from '../icon/icon.component';

interface Report {
  label: string;
  route: string;
  icon: string;
  /** Older addresses that open the same report. */
  aliases: string[];
}

/**
 * The owner's four reports, in reading order: today first, then how Dima grows, what it earns, and what
 * keeps creators (with the data health behind every report).
 */
const REPORTS: Report[] = [
  { label: 'Overview', route: '/dashboard', icon: 'overview', aliases: ['/analytics'] },
  { label: 'Growth', route: '/growth', icon: 'chart', aliases: [] },
  { label: 'Commercial', route: '/commercial', icon: 'dollar', aliases: [] },
  { label: 'Insights', route: '/insights', icon: 'bulb', aliases: [] },
];

const pathOf = (url: string): string => url.split(/[?#]/)[0];

/**
 * Switches between the Overview, Growth, Commercial and Insights reports. Put `<app-report-tabs />` first
 * inside the page's `.lf-main`, above the page header, so it sits in the same place on every report. The
 * Overview tab in the main navigation stays lit on every report.
 */
@Component({
  selector: 'app-report-tabs',
  template: `
    <nav class="rt" aria-label="Reports">
      @for (report of reports; track report.route) {
        <a
          class="rt__tab"
          [routerLink]="report.route"
          [class.is-active]="isActive(report)"
          [attr.aria-current]="isActive(report) ? 'page' : null"
          [attr.data-report]="report.route.slice(1)"
          ><app-icon class="rt__icon" [name]="report.icon" /><span>{{ report.label }}</span></a
        >
      }
    </nav>
  `,
  styleUrl: './report-tabs.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, IconComponent],
})
export class ReportTabsComponent {
  private readonly router = inject(Router);
  readonly reports = REPORTS;

  private readonly path = toSignal(
    this.router.events.pipe(
      filter((event): event is NavigationEnd => event instanceof NavigationEnd),
      map((event) => pathOf(event.urlAfterRedirects)),
    ),
    { initialValue: pathOf(this.router.url) },
  );

  isActive(report: Report): boolean {
    const path = this.path();
    return [report.route, ...report.aliases].some((route) => path === route || path.startsWith(`${route}/`));
  }
}
