import { Component, ChangeDetectionStrategy, ElementRef, afterRenderEffect, computed, inject, input, untracked } from '@angular/core';
import { NgTemplateOutlet } from '@angular/common';
import type { AlertMotion } from './overlay-model.generated';
import type { AlertKeyframes, MotionPhase, MotionProperty } from './overlay-keyframes.generated';
import { motionStop, motionWindows } from './overlay-motion-timing';
import { playKeyframeSequence } from './overlay-keyframe-player';
@Component({
  selector: 'app-overlay-keyframe-phase', imports: [NgTemplateOutlet], changeDetection: ChangeDetectionStrategy.OnPush,
  // A phase without its own keyframes needs no property wrappers (each fills its box, so the layout is the same). The
  // switch follows the keyframes only, never the playback, so a playing alert never moves its content.
  template: `<ng-template #content><ng-content /></ng-template>@if (animated()) {<div class="kf-property" data-kf-property="x"><div class="kf-property" data-kf-property="y"><div class="kf-property" data-kf-property="rotation"><div class="kf-property" data-kf-property="scale"><div class="kf-property" data-kf-property="opacity"><ng-container [ngTemplateOutlet]="content" /></div></div></div></div></div>} @else {<ng-container [ngTemplateOutlet]="content" />}`,
  styles: `:host,.kf-property { display:block; width:100%; height:100%; transform-origin:center; overflow:visible }`
})
export class OverlayKeyframePhaseComponent {
  readonly keyframes = input<AlertKeyframes>(); readonly phase = input.required<MotionPhase>();
  readonly motion = input.required<AlertMotion>(); readonly duration = input(5);
  readonly playbackKey = input<string | number>(0); readonly seekTime = input<number | null>(null);
  readonly animated = computed(() => !!this.keyframes()?.[this.phase()]);
  private readonly host = inject<ElementRef<HTMLElement>>(ElementRef).nativeElement;
  private player?: ReturnType<typeof playKeyframeSequence>;
  constructor() {
    afterRenderEffect(cleanup => {
      const keyframes = this.keyframes(), phase = this.phase(), sequence = keyframes?.[phase];
      const motion = this.motion(), total = this.duration(), key = this.playbackKey();
      if (!key || !sequence) return;
      // These first five elements belong to this phase; nested phases project after them.
      const nodes = [...this.host.querySelectorAll<HTMLElement>('.kf-property')].slice(0, 5);
      const elements = Object.fromEntries(nodes.map(node => [node.dataset['kfProperty'], node])) as Record<MotionProperty, HTMLElement>;
      const preference = matchMedia('(prefers-reduced-motion: reduce)');
      const play = () => playKeyframeSequence(elements, sequence, phase, motionWindows(motion, total, keyframes)[phase], total, preference.matches, motionStop(motion, total));
      let player = play(); this.player = player;
      const time = untracked(this.seekTime); if (time !== null) player.seek(time);
      const changed = () => { const elapsed = untracked(this.seekTime) ?? player.time(); player.cancel(); player = play(); this.player = player; player.seek(elapsed, untracked(this.seekTime) !== null); };
      preference.addEventListener('change', changed);
      cleanup(() => { player.cancel(); this.player = undefined; preference.removeEventListener('change', changed); });
    });
    afterRenderEffect(() => { const time = this.seekTime(); if (time !== null) this.player?.seek(time); });
  }
}
