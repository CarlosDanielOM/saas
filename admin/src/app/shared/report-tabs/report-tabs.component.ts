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
  /** Pages inside the report: the tab stays lit there, read out as "current" rather than "current page". */
  sections?: string[];
}

/**
 * The owner's four reports, in reading order: today first, then how Dima grows, what it earns, and what
 * keeps creators (with the data health behind every report).
 */
const REPORTS: Report[] = [
  { label: 'Overview', route: '/dashboard', icon: 'overview', aliases: ['/analytics'] },
  // Stream engagement, the creator list, creator health and timelines belong to Growth: they keep Growth lit without a fifth tab.
  {
    label: 'Growth',
    route: '/growth',
    icon: 'chart',
    aliases: [],
    sections: ['/engagement', '/creators', '/creator-health', '/creator-timeline'],
  },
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
          [attr.aria-current]="current(report)"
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
    return this.current(report) !== null;
  }

  current(report: Report): 'page' | 'true' | null {
    const path = this.path();
    const within = (route: string) => path === route || path.startsWith(`${route}/`);
    if ([report.route, ...report.aliases].some(within)) return 'page';
    return (report.sections ?? []).some(within) ? 'true' : null;
  }
}
