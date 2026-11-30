import { ChangeDetectionStrategy, Component, inject } from '@angular/core';
import { Router, RouterLink } from '@angular/router';
import { LucideAngularModule, Shield, Zap, BarChart3, Volume2, ArrowRight, Sun, Moon } from 'lucide-angular';

import { CountUpDirective } from '../../shared/directives/count-up.directive';
import { LandingAnalyticsService } from './landing-analytics.service';
import { ThemeService } from '../../services/theme.service';
import { usePageStyles } from '../../shared/utils/page-styles';
import { LandingMocksStylesComponent } from './landing-mocks-styles.component';

@Component({
  selector: 'app-landing-mock-18',
  imports: [LucideAngularModule, RouterLink, CountUpDirective],
  templateUrl: './landing-mock-18.component.html',
  styleUrl: './landing-mock-18.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush
})
export class LandingMock18Component {
  /** Rules from the former global stylesheet that only the mocks use. */
  private readonly mockStyles = usePageStyles(LandingMocksStylesComponent);

  private readonly router = inject(Router);
  private readonly analytics = inject(LandingAnalyticsService);
  private readonly themeService = inject(ThemeService);

  readonly siteStats = this.analytics.siteStats;
  readonly liveChannels = this.analytics.liveChannels;
  readonly theme = this.themeService.theme;
  readonly isDarkMode = this.themeService.isDarkMode;

  readonly shieldIcon = Shield;
  readonly zapIcon = Zap;
  readonly chartIcon = BarChart3;
  readonly volumeIcon = Volume2;
  readonly arrowIcon = ArrowRight;
  readonly sunIcon = Sun;
  readonly moonIcon = Moon;

  toggleTheme(): void {
    this.themeService.toggleTheme();
  }

  onLogin(): void {
    void this.router.navigate(['/login']);
  }

  onDiscord(): void {
    window.open('https://discord.gg/', '_blank');
  }

  scrollTo(id: string) {
    document.getElementById(id)?.scrollIntoView({ behavior: 'smooth' });
  }
}
