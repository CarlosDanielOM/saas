import { ChangeDetectionStrategy, Component } from '@angular/core';

import { MASCOT_FILLS, MASCOT_PATHS, MASCOT_REFLECTION, MASCOT_VIEWBOX } from './mascot-paths';

let nextId = 0;

/**
 * The DomDimaBot robot as articulated SVG layers (same structure as dimadocs MascotFigure.astro). Decorative: the button
 * around it carries the label. Motion follows state attributes on any ancestor (`data-am-state`, `data-am-pose`, …,
 * see mascot-figure.component.css), so the panel can reuse it (e.g. in its header) by setting `data-am-state` on a wrapper.
 */
@Component({
  selector: 'app-mascot-figure',
  changeDetection: ChangeDetectionStrategy.OnPush,
  styleUrl: './mascot-figure.component.css',
  template: `
    <svg class="am-figure" [attr.viewBox]="viewBox" fill-rule="evenodd" aria-hidden="true" focusable="false">
      <defs>
        <radialGradient [attr.id]="id + '-glow'">
          <stop stop-color="#f2fbff" />
          <stop offset="1" stop-color="#f2fbff" stop-opacity="0" />
        </radialGradient>
      </defs>
      <g class="am-figure__float">
        <g class="am-figure__head">
          <path class="am-figure__signal" [attr.fill]="fills.signal" [attr.d]="paths.signal" />
          <path [attr.fill]="fills.outline" [attr.d]="paths.outline" />
          <path [attr.fill]="fills.housing" [attr.d]="paths.housing" />
          <path [attr.fill]="fills.rim" [attr.d]="paths.rim" />
          <path [attr.fill]="fills.bezel" [attr.d]="paths.bezel" />
          <path [attr.fill]="fills.displayEdge" [attr.d]="paths.displayEdge" />
          <path [attr.fill]="fills.display" [attr.d]="paths.display" />
          <g [attr.fill]="'url(#' + id + '-glow)'">
            <ellipse [attr.cx]="glow[0].cx" [attr.cy]="glow[0].cy" [attr.rx]="glow[0].rx" [attr.ry]="glow[0].ry" [attr.opacity]="glow[0].opacity" />
            <ellipse [attr.cx]="glow[1].cx" [attr.cy]="glow[1].cy" [attr.rx]="glow[1].rx" [attr.ry]="glow[1].ry" [attr.opacity]="glow[1].opacity" />
            <ellipse [attr.cx]="glow[2].cx" [attr.cy]="glow[2].cy" [attr.rx]="glow[2].rx" [attr.ry]="glow[2].ry" [attr.opacity]="glow[2].opacity" />
          </g>
          <g class="am-figure__eyes">
            <path [attr.fill]="fills.eyeLeft" [attr.d]="paths.eyeLeft" />
            <path class="am-figure__eye-right" [attr.fill]="fills.eyeRight" [attr.d]="paths.eyeRight" />
            <path class="am-figure__wink" [attr.fill]="fills.wink" [attr.d]="paths.wink" />
          </g>
          <path class="am-figure__moustache" [attr.fill]="fills.moustache" [attr.d]="paths.moustache" />
          <path [attr.fill]="fills.button" [attr.d]="paths.button" />
          <path [attr.fill]="fills.earpieces" [attr.d]="paths.earpieces" />
          <path [attr.fill]="fills.earpiecesShine" [attr.d]="paths.earpiecesShine" />
          <path [attr.fill]="fills.antennae" [attr.d]="paths.antennae" />
          <path [attr.fill]="fills.antennaeShine" [attr.d]="paths.antennaeShine" />
        </g>
      </g>
    </svg>
  `,
})
export class MascotFigureComponent {
  readonly id = `am-fig-${nextId++}`;
  readonly viewBox = MASCOT_VIEWBOX;
  readonly paths = MASCOT_PATHS;
  readonly fills = MASCOT_FILLS;
  readonly glow = MASCOT_REFLECTION;
}
