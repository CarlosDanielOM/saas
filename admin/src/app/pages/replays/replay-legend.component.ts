import { ChangeDetectionStrategy, Component } from '@angular/core';

/** What the wireframe's shapes stand for. Used beside the player and on the "pick a session" tile. */
@Component({
  selector: 'app-replay-legend',
  template: `
    <p class="lf-note">
      A masked wireframe of the real layout at each moment, not a video: every shape is a control's kind and position. Text, typed
      values, pictures and names are never recorded.
    </p>
    <ul class="rp-key">
      <li><span class="rp-key__swatch" data-role="button"></span>Button, link, tab or menu</li>
      <li><span class="rp-key__swatch" data-role="save"></span>Save, Add or Next</li>
      <li><span class="rp-key__swatch" data-role="delete"></span>Delete</li>
      <li><span class="rp-key__swatch" data-role="field"></span>Text field, dropdown or search</li>
      <li><span class="rp-key__swatch" data-role="toggle"></span>Switch</li>
      <li><span class="rp-key__swatch" data-role="panel"></span>Panel, navigation or heading</li>
      <li><span class="rp-key__swatch" data-role="dialog"></span>Dialog (dims what is behind it)</li>
      <li><span class="rp-key__dot"></span>Pointer, with a ring when it presses</li>
      <li><span class="rp-key__dot rp-key__dot--warn"></span>Repeated presses</li>
    </ul>
  `,
  styles: [
    `
      :host { display: grid; gap: 0.6rem; }
      .rp-key { display: grid; gap: 0.45rem; margin: 0; padding: 0; list-style: none; font-size: 0.85rem; }
      .rp-key li { display: flex; align-items: center; gap: 0.6rem; }
      .rp-key__swatch { display: inline-flex; flex-shrink: 0; width: 2.6rem; height: 1.1rem; box-sizing: border-box; border: 1.5px solid var(--accent-line); border-radius: 999px; background: var(--accent-soft); }
      .rp-key__swatch[data-role='save'] { border-color: var(--accent-solid); background: var(--accent-solid); }
      .rp-key__swatch[data-role='delete'] { border-color: var(--danger); background: var(--danger-soft); }
      .rp-key__swatch[data-role='field'] { border-color: var(--line-strong); border-radius: 0.3rem; background: var(--input-bg); }
      .rp-key__swatch[data-role='toggle'] { width: 1.9rem; border-width: 2px; }
      .rp-key__swatch[data-role='panel'] { border: 1px solid var(--line-strong); border-radius: 0.3rem; background: var(--tile-2); }
      .rp-key__swatch[data-role='dialog'] { border: 1px solid var(--line-strong); border-radius: 0.3rem; background: var(--tile); box-shadow: 0 0 0 3px rgba(8, 10, 14, 0.25); }
      .rp-key__dot { flex-shrink: 0; width: 0.9rem; height: 0.9rem; margin-inline: 0.85rem; box-sizing: border-box; border: 2px solid var(--fg); border-radius: 50%; background: var(--accent-solid); }
      .rp-key__dot--warn { border-color: var(--warn); background: var(--warn-soft); }
    `,
  ],
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class ReplayLegendComponent {}
