import { ChangeDetectionStrategy, Component, inject, input } from '@angular/core';

import { LanguageService } from '../../../../services/language.service';
import { GoalsComponent } from './goals.component';

/**
 * `<app-channel-goals>` on the dashboard. Goals live in a folded section, so the
 * goals code (forms, Twitch goals) downloads, and its 5-second refresh starts, only
 * once `active` turns true (the fold opened, or a #goals link). It then stays
 * loaded, so closing and reopening the fold keeps what the streamer was doing.
 */
@Component({
  selector: 'app-channel-goals',
  imports: [GoalsComponent],
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `
    @defer (when active()) {
      <app-channel-goals-panel [channelID]="channelID()" [streamer]="streamer()" />
    } @loading (after 150ms) {
      <p role="status">{{ t('channelGoals.loading') }}</p>
    } @error {
      <p class="goals-section__error" role="alert">
        {{ t('channelGoals.loadError') }}
        <button type="button" (click)="reloadPage()">{{ t('common.refresh') }}</button>
      </p>
    }
  `,
  // Same look as the goals panel's own loading and error lines.
  styles: [`
    :host { display: block; min-width: 0; color: var(--fg, #14151a); }
    p { margin: 0; }
    .goals-section__error { color: #b91c1c; font-size: .85rem; }
    :host-context(html.dark) .goals-section__error { color: #fca5a5; }
    button {
      min-height: 44px; margin-inline-start: .5rem; padding: .5rem .85rem; border: 1px solid var(--line, rgba(15, 17, 21, .08));
      border-radius: 999px; background: var(--btn, #eef0f5); color: inherit; font: inherit; font-size: .8rem; font-weight: 700; cursor: pointer;
    }
    button:focus-visible { outline: 2px solid var(--accent, #7c3aed); outline-offset: 3px; }
  `]
})
export class GoalsSectionComponent {
  private readonly language = inject(LanguageService);
  readonly channelID = input.required<string>();
  /** Channel login, for links to the streamer's Twitch dashboard. */
  readonly streamer = input('');
  /** Load the goals now. Once true it stays loaded. */
  readonly active = input(true);

  t(key: string): string {
    return this.language.translate(key);
  }

  /** A chunk that failed to download is not fetched again by the browser; a reload is the way back. */
  reloadPage(): void {
    location.reload();
  }
}
