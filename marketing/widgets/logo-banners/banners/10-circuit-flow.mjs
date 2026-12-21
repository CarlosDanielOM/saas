import { robot, wordmark, pace, keyframes, blink, twinkle, FAST } from '../lib/parts.mjs';

// Circuit traces, each drawn from the board edge toward the robot chip (chip box ≈ x 70–230, y 30–170).
const TRACES = [
  'M0 52 H34 L52 70 H70',
  'M0 100 H70',
  'M0 150 H30 L48 132 H70',
  'M120 0 V30',
  'M180 0 V12 L196 22 V30',
  'M120 200 V170',
  'M700 24 H330 L312 6 H200 L180 26 V30',
  'M700 182 H360 L340 196 H190 L170 180 V170',
];

// Pulses. The old pulse was a glowing dash, 9% of its trace long, that ran from just before the start to just past
// the end in 3 s with cubic-bezier(.5,0,.9,.6). Here every straight piece of a trace has its own glowing dash that
// slides along that piece inside a window cut at the piece's ends, so the pulse turns the corners with the trace and
// keeps its round, soft glow. All dashes move with the pulse's position along the whole trace, so they share one
// timing curve (30 steps a second); a dash is only seen while it is inside its own window.
const DASH = 0.09, PAD = 16, CAP = 1.5; // PAD holds the glow beside the dash; CAP is the round end of the 3px line
const r2 = (v) => +v.toFixed(2);
const pulse = (d, i) => {
  const pts = [];
  for (const [, c, a, b] of d.matchAll(/([MLHV])\s*(-?[\d.]+)(?:\s+(-?[\d.]+))?/g)) {
    const [x, y] = pts.length ? pts[pts.length - 1] : [0, 0];
    pts.push(c === 'H' ? [+a, y] : c === 'V' ? [x, +a] : [+a, +b]);
  }
  const segs = pts.slice(1).map((q, j) => {
    const p = pts[j], len = Math.hypot(q[0] - p[0], q[1] - p[1]);
    return { p, q, len, u: [(q[0] - p[0]) / len, (q[1] - p[1]) / len] };
  });
  const total = segs.reduce((n, g) => n + g.len, 0), L = total * DASH;
  const delay = i % 2 ? ';animation-delay:1.5s' : ''; // every other trace starts half a cycle later
  let at = 0; // distance along the trace where this piece starts
  return segs.map(({ p, q, len, u }, j) => {
    // The window spans the piece along its longer axis (cut exactly at the corners, so the next piece takes over) and
    // PAD across it. Only the trace's two ends get room for the round cap.
    const k = Math.abs(q[0] - p[0]) >= Math.abs(q[1] - p[1]) ? 0 : 1;
    const lo = [0, 1].map((a) => Math.min(p[a], q[a])), hi = [0, 1].map((a) => Math.max(p[a], q[a]));
    const o = 1 - k;
    lo[o] -= PAD; hi[o] += PAD;
    const grow = (pt, by) => { if (pt[k] === lo[k]) lo[k] -= by; else hi[k] += by; };
    if (j === 0) grow(p, CAP);
    if (j === segs.length - 1) grow(q, CAP);
    // The dash ends at the piece's start when its head is at distance \`at\`; it then moves along the piece's direction
    // as the head runs from 0 to the trace length + L.
    const tail = [p[0] - u[0] * L, p[1] - u[1] * L];
    const bx = Math.min(tail[0], p[0]) - 2, by = Math.min(tail[1], p[1]) - 2;
    const bw = Math.abs(tail[0] - p[0]) + 4, bh = Math.abs(tail[1] - p[1]) + 4;
    const from = [-at * u[0], -at * u[1]], to = [(total + L - at) * u[0], (total + L - at) * u[1]];
    const name = `p${i}s${j}`;
    at += len;
    return {
      html: `<div class="win" style="left:${r2(lo[0])}px;top:${r2(lo[1])}px;width:${r2(hi[0] - lo[0])}px;height:${r2(hi[1] - lo[1])}px">` +
        `<div class="dash" style="left:${r2(bx - lo[0])}px;top:${r2(by - lo[1])}px;animation-name:${name}${delay}">` +
        `<svg viewBox="${r2(bx)} ${r2(by)} ${r2(bw)} ${r2(bh)}" style="width:${r2(bw)}px;height:${r2(bh)}px">` +
        `<path d="M${r2(tail[0])} ${r2(tail[1])}L${r2(p[0])} ${r2(p[1])}"/></svg></div></div>`,
      css: `@keyframes ${name}{from{transform:translate(${r2(from[0])}px,${r2(from[1])}px)}to{transform:translate(${r2(to[0])}px,${r2(to[1])}px)}}`,
    };
  });
};
const PULSES = TRACES.flatMap(pulse);
// Solder pads at the board edge, drawn above the pulses so each pulse comes out from under its pad.
const PADS = [[6, 52], [6, 100], [6, 150], [120, 6], [180, 6], [694, 24], [694, 182], [120, 194]];

export default {
  id: 'circuit-flow',
  name: 'Circuit Flow',
  idea: 'The robot is the CPU on a glowing circuit board. Light pulses race along the traces into the chip, and each arrival flashes its LED, antennae and the wordmark.',
  w: 720, h: 220, minW: 405,
  html: () => `<div class="pcb">
  <svg class="traces" viewBox="0 0 700 200" preserveAspectRatio="none" aria-hidden="true"><g class="dim">${TRACES.map((d) => `<path d="${d}"/>`).join('')}</g></svg>
  <div class="pulses" aria-hidden="true">${PULSES.map((p) => p.html).join('')}</div>
  <div class="pads" aria-hidden="true">${PADS.map(([x, y]) => `<i style="left:${x}px;top:${y}px"></i>`).join('')}</div>
  <div class="chip"><i class="flare"></i><i class="pins"></i>${robot({ led: '#fff', tips: '#fff' })}</div>
  <div class="wm"><div class="wm-flare" aria-hidden="true">${wordmark({ tag: true })}</div>${wordmark({ tag: true })}</div>
  <span class="silk">DMB-01 · REV A</span>
</div>`,
  css: `
.pcb{position:absolute;inset:10px;border-radius:20px;overflow:hidden;
  background:radial-gradient(circle,rgba(158,105,255,.16) 0 1px,transparent 1.5px) 0 0/16px 16px,linear-gradient(135deg,#140a2b,#0b0619 60%,#160b30);
  box-shadow:0 12px 30px rgba(0,0,0,.55),inset 0 0 0 1px rgba(158,105,255,.3)}
.traces{position:absolute;inset:0;width:100%;height:100%}
.traces path{fill:none;stroke-linecap:round;stroke-linejoin:round}
.dim path{stroke:#3a2470;stroke-width:3}
/* Each pad is its own tiny layer: drawn together they would make one board-sized layer that is redrawn with every
   pulse step. */
.pads i{position:absolute;width:10px;height:10px;margin:-5px 0 0 -5px;border-radius:50%;background:#1b1033;border:2px solid #6b47b8;will-change:transform}
.pulses{position:absolute;inset:0}
.win{position:absolute;overflow:hidden}
.dash{position:absolute;animation-duration:3s;animation-iteration-count:infinite;animation-fill-mode:backwards;animation-timing-function:cubic-bezier(.5,0,.9,.6);${pace(3, [0.5, 0, 0.9, 0.6], FAST)}}
.dash svg{filter:drop-shadow(0 0 3px #d283f2) drop-shadow(0 0 6px #9e69ff)}
.dash path{fill:none;stroke:#f6e9ff;stroke-width:3;stroke-linecap:round}
${PULSES.map((p) => p.css).join('\n')}
.chip{position:absolute;left:70px;top:30px;width:160px;height:140px;border-radius:18px;display:grid;place-items:center;
  background:linear-gradient(160deg,#2a1856,#150a2e);box-shadow:inset 0 0 0 2px #5d37a8,0 0 0 4px rgba(93,55,168,.25)}
/* Each arrival flashes the chip, LED, antenna tips and wordmark: bright copies that fade out. The pulses already
   redraw the board 30 times a second, so everything here moves on that grid too. */
.flare{position:absolute;inset:0;border-radius:18px;pointer-events:none;
  box-shadow:inset 0 0 0 2px #d283f2,0 0 0 4px rgba(210,131,242,.5),0 0 28px rgba(210,131,242,.65);animation:flare 1.5s ease-out infinite}
${keyframes('flare', 1.5, [[0, 'opacity:1'], [35, 'opacity:0'], [100, 'opacity:0']], 'ease-out', FAST)}
${keyframes('flash', 1.5, [[0, 'opacity:1'], [40, 'opacity:0'], [100, 'opacity:0']], 'ease-out', FAST)}
.pins{position:absolute;inset:-8px;pointer-events:none;
  background:repeating-linear-gradient(90deg,#8a6bc9 0 6px,transparent 6px 18px) 14px 0/calc(100% - 28px) 6px no-repeat,
    repeating-linear-gradient(90deg,#8a6bc9 0 6px,transparent 6px 18px) 14px 100%/calc(100% - 28px) 6px no-repeat,
    repeating-linear-gradient(0deg,#8a6bc9 0 6px,transparent 6px 18px) 0 14px/6px calc(100% - 28px) no-repeat,
    repeating-linear-gradient(0deg,#8a6bc9 0 6px,transparent 6px 18px) 100% 14px/6px calc(100% - 28px) no-repeat}
.chip .dm-robot{width:122px;margin-top:4px}
.chip .r-led,.chip .r-tip{animation:flash 1.5s ease-out infinite}
.chip .r-eye{animation:bl 4s infinite}
${blink('bl', 4, FAST)}
.wm{position:absolute;left:262px;top:50%;transform:translateY(-50%)}
.wm .dm-word{width:410px;color:#fff}
.wm svg{filter:drop-shadow(0 0 2px rgba(158,105,255,.4))}
.wm-flare{position:absolute;inset:0}
/* The flash fades the copy's letters and its spark one by one: fading the copy as a group would cost an extra
   render pass on every frame while the spark turns inside it. */
.wm-flare .w-main{animation:flash 1.5s ease-out infinite}
.wm .wm-flare .w-spark-box{animation:tw 3s ease-in-out infinite,flash 1.5s ease-out infinite}
.wm-flare svg{filter:drop-shadow(0 0 8px rgba(210,131,242,.85))}
.wm .w-tag{fill:#cdb8ff}
.wm .w-spark{fill:#ffb0f6}
.wm .w-spark-box{animation:tw 3s ease-in-out infinite}
${twinkle('tw', 3, FAST)}
.silk{position:absolute;right:24px;top:40px;font:700 9px/1 ui-monospace,"Consolas","DejaVu Sans Mono",monospace;letter-spacing:.2em;color:#4b3383}
`,
};
