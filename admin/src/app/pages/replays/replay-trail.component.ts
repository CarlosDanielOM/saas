import { ChangeDetectionStrategy, Component, ElementRef, computed, effect, input, output, untracked, viewChild } from '@angular/core';

import { plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { HOTSPOT_ICON, Hotspot, HotspotType, TrailEvent, clock, pageLabel, span } from './replay-model';

/**
 * Under the player: the moments that may show friction (each plays from just before it) and the readable event
 * trail (each row jumps there and pauses). The current event is marked and kept in view while playing.
 */
@Component({
  selector: 'app-replay-trail',
  templateUrl: './replay-trail.component.html',
  styleUrl: './replay-trail.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
})
export class ReplayTrailComponent {
  readonly trail = input.required<TrailEvent[]>();
  readonly hotspots = input.required<Hotspot[]>();
  /** Index in `trail` of the event on screen; -1 before the first. */
  readonly current = input(-1);
  readonly playing = input(false);
  readonly jump = output<TrailEvent>();
  readonly watch = output<Hotspot>();

  private readonly list = viewChild<ElementRef<HTMLElement>>('list');

  readonly hotLabel: Record<HotspotType, string> = { repeat: 'Repeated', error: 'Error', invalid: 'Refused', backtrack: 'Went back' };
  readonly idleText = span;

  /** Trail rows with the page named only where it changes. */
  readonly rows = computed(() =>
    this.trail().map((event, i, all) => ({ event, time: clock(event.ms), page: i === 0 || all[i - 1].page !== event.page ? pageLabel(event.page) : null })),
  );
  readonly hotRows = computed(() => this.hotspots().map((spot) => ({ spot, icon: HOTSPOT_ICON[spot.type], time: clock(spot.ms) })));
  /** One line: how many moments, of which kinds; or that there are none. */
  readonly summary = computed(() => {
    const spots = this.hotspots();
    if (!spots.length) return { none: true, title: 'No signs of friction', text: 'No repeated presses, errors, refused inputs or quick returns to a page.' };
    const count = (type: HotspotType) => spots.filter((spot) => spot.type === type).length;
    const parts = [
      count('repeat') ? plural(count('repeat'), 'burst of repeated presses', 'bursts of repeated presses') : null,
      count('error') ? plural(count('error'), 'error') : null,
      count('invalid') ? plural(count('invalid'), 'refused input') : null,
      count('backtrack') ? plural(count('backtrack'), 'quick return', 'quick returns') : null,
    ].filter(Boolean);
    return {
      none: false,
      title: `${plural(spots.length, 'moment')} that may show friction`,
      text: `${parts.join(', ')}. Signs, not proof: watch each one to judge.`,
    };
  });

  constructor() {
    effect(() => {
      const current = this.current();
      if (!this.playing() || current < 0) return;
      untracked(() => requestAnimationFrame(() => this.keepInView()));
    });
  }

  /** Scroll the list (never the page) so the current row stays visible. */
  private keepInView(): void {
    const list = this.list()?.nativeElement;
    const row = list?.querySelector<HTMLElement>('[aria-current="step"]');
    if (!list || !row) return;
    // The list is positioned, so offsetTop is measured from its top.
    const top = row.offsetTop;
    if (top < list.scrollTop || top + row.offsetHeight > list.scrollTop + list.clientHeight) {
      list.scrollTop = Math.max(0, top - list.clientHeight / 3);
    }
  }
}
