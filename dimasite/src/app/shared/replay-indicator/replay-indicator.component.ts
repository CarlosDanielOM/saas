import { ChangeDetectionStrategy, Component, ElementRef, computed, inject, signal, viewChild } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { NavigationStart, Router, RouterLink } from '@angular/router';
import { filter } from 'rxjs';

import { LanguageService } from '../../services/language.service';
import { ReplayRecorderService } from '../../services/replay/replay-recorder.service';
import { ToastService } from '../../services/toast.service';

/**
 * Navbar pill shown while the opt-in interaction replay records this tab. It opens a small
 * non-modal dialog that says what is recorded and stops it with one more tap (which turns replay
 * off and deletes the recordings). The whole control is a private zone: using it is not recorded.
 */
@Component({
  selector: 'app-replay-indicator',
  imports: [RouterLink],
  templateUrl: './replay-indicator.component.html',
  styleUrl: './replay-indicator.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  host: {
    'data-replay-private': '',
    '[class.has-indicator]': 'visible()',
    '(document:click)': 'onDocumentClick($event)',
    '(document:keydown.escape)': 'onEscape()'
  }
})
export class ReplayIndicatorComponent {
  private readonly recorder = inject(ReplayRecorderService);
  private readonly languageService = inject(LanguageService);
  private readonly toast = inject(ToastService);
  private readonly host = inject<ElementRef<HTMLElement>>(ElementRef);
  private readonly trigger = viewChild<ElementRef<HTMLButtonElement>>('trigger');
  private readonly dialog = viewChild<ElementRef<HTMLElement>>('dialog');

  readonly recording = this.recorder.recording;
  readonly open = signal(false);
  readonly busy = signal(false);
  readonly failed = signal(false);
  /** Shown while recording, and kept after a failed stop so the person can try again. */
  readonly visible = computed(() => this.recording() || this.open());
  readonly settingsLink = computed(() => ['/', this.recorder.ownLogin(), 'profile']);

  constructor() {
    // Moving to another page closes the popover (not while a stop is still saving).
    inject(Router)
      .events.pipe(
        filter((event) => event instanceof NavigationStart),
        takeUntilDestroyed()
      )
      .subscribe(() => this.close(false));
  }

  t(key: string): string {
    return this.languageService.translate(key);
  }

  toggle(): void {
    if (this.open()) {
      this.close(true);
      return;
    }
    this.failed.set(false);
    this.open.set(true);
    queueMicrotask(() => this.dialog()?.nativeElement.focus());
  }

  /** Closes the popover; the layout also calls this when it opens its own menus. */
  close(returnFocus: boolean): void {
    if (!this.open() || this.busy()) return;
    this.open.set(false);
    if (returnFocus) this.restoreFocus();
  }

  async stop(): Promise<void> {
    if (this.busy()) return;
    this.busy.set(true);
    this.failed.set(false);
    const turnedOff = await this.recorder.stopAndTurnOff();
    this.busy.set(false);
    if (!turnedOff) {
      // Recording is already stopped in this tab; say that turning it off did not save.
      this.failed.set(true);
      return;
    }
    this.open.set(false);
    this.toast.success(this.t('navbar.replay.stoppedTitle'), this.t('navbar.replay.stoppedCopy'));
    this.restoreFocus();
  }

  onDocumentClick(event: MouseEvent): void {
    if (!this.open() || this.busy()) return;
    const target = event.target instanceof Node ? event.target : null;
    if (target && this.host.nativeElement.contains(target)) return;
    this.close(false);
  }

  onEscape(): void {
    this.close(true);
  }

  private restoreFocus(): void {
    queueMicrotask(() => {
      const trigger = this.trigger()?.nativeElement;
      if (trigger?.isConnected) {
        trigger.focus();
        return;
      }
      // The pill is gone (recording stopped): continue from the page's main content.
      const main = document.querySelector<HTMLElement>('main');
      if (!main) return;
      if (!main.hasAttribute('tabindex')) main.setAttribute('tabindex', '-1');
      main.focus({ preventScroll: true });
    });
  }
}
