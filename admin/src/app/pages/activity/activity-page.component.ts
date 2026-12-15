import { ChangeDetectionStrategy, Component, inject } from '@angular/core';
import { toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute, RouterLink } from '@angular/router';

import { FeedExplorerComponent } from '../../shared/feed/feed-explorer.component';
import { IconComponent } from '../../shared/icon/icon.component';
import { timelineLink } from '../creator-health/creator-health-links';

/**
 * "What just happened?": everything the bot did and heard, for every channel, one streamer or one viewer.
 * Under the title: who the creators are (`/creators`), where they may get stuck (`/replays`), who may need help on
 * stream (`/creator-health`) and, with one channel picked, its creator's timeline. Plain links, so this page makes no
 * extra requests.
 */
@Component({
  selector: 'app-activity-page',
  templateUrl: './activity-page.component.html',
  styles: [
    `
      .ap-links { display: flex; flex-wrap: wrap; gap: 0.15rem 1rem; }
      .ap-link { display: inline-flex; align-items: center; gap: 0.4rem; min-height: 2.75rem; color: var(--accent); font-size: 0.88rem; font-weight: 700; line-height: 1.3; }
      .ap-link:hover { text-decoration: underline; text-underline-offset: 3px; }
      .ap-link app-icon { flex-shrink: 0; width: 1rem; height: 1rem; }
    `,
  ],
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [FeedExplorerComponent, IconComponent, RouterLink],
})
export class ActivityPageComponent {
  private readonly params = toSignal(inject(ActivatedRoute).queryParamMap, { requireSync: true });

  get replayFilter() {
    const channelID = this.params().get('channel');
    return channelID && /^[1-9]\d{0,19}$/.test(channelID) ? { platform: 'twitch', channelID } : null;
  }

  /** With one Twitch channel picked, that creator's combined timeline. */
  get timeline(): string[] | null {
    const filter = this.replayFilter;
    return filter ? timelineLink('twitch', filter.channelID) : null;
  }
}
