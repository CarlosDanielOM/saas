import { ChangeDetectionStrategy, Component, inject } from '@angular/core';
import { Router, RouterLink } from '@angular/router';
import { LucideAngularModule, Users, Heart, Trophy, MessageCircle, ArrowRight } from 'lucide-angular';

import { CountUpDirective } from '../../shared/directives/count-up.directive';
import { LandingAnalyticsService } from './landing-analytics.service';
import { usePageStyles } from '../../shared/utils/page-styles';
import { LandingMocksStylesComponent } from './landing-mocks-styles.component';

@Component({
  selector: 'app-landing-mock-5',
  imports: [LucideAngularModule, RouterLink, CountUpDirective],
  templateUrl: './landing-mock-5.component.html',
  styleUrl: './landing-mock-5.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush
})
export class LandingMock5Component {
  /** Rules from the former global stylesheet that only the mocks use. */
  private readonly mockStyles = usePageStyles(LandingMocksStylesComponent);

  private readonly router = inject(Router);
  private readonly analytics = inject(LandingAnalyticsService);

  readonly siteStats = this.analytics.siteStats;
  readonly liveChannels = this.analytics.liveChannels;

  readonly usersIcon = Users;
  readonly heartIcon = Heart;
  readonly trophyIcon = Trophy;
  readonly chatIcon = MessageCircle;
  readonly arrowIcon = ArrowRight;

  onLogin(): void {
    void this.router.navigate(['/login']);
  }

  onDiscord(): void {
    window.open('https://discord.gg/', '_blank');
  }

  scrollTo(id: string): void {
    document.getElementById(id)?.scrollIntoView({ behavior: 'smooth' });
  }
}
