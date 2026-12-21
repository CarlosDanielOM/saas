import { robot, wordmark } from '../lib/parts.mjs';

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

export default {
  id: 'circuit-flow',
  name: 'Circuit Flow',
  idea: 'The robot is the CPU on a glowing circuit board. Light pulses race along the traces into the chip, and each arrival flashes its LED, antennae and the wordmark.',
  w: 720, h: 220, minW: 440,
  html: () => `<div class="pcb">
  <svg class="traces" viewBox="0 0 700 200" preserveAspectRatio="none" aria-hidden="true">
    <g class="dim">${TRACES.map((d) => `<path d="${d}"/>`).join('')}</g>
    <g class="pulse p1">${TRACES.filter((_, i) => i % 2 === 0).map((d) => `<path pathLength="100" d="${d}"/>`).join('')}</g>
    <g class="pulse p2">${TRACES.filter((_, i) => i % 2 === 1).map((d) => `<path pathLength="100" d="${d}"/>`).join('')}</g>
    <g class="pads"><circle cx="6" cy="52" r="4"/><circle cx="6" cy="100" r="4"/><circle cx="6" cy="150" r="4"/><circle cx="120" cy="6" r="4"/><circle cx="180" cy="6" r="4"/><circle cx="694" cy="24" r="4"/><circle cx="694" cy="182" r="4"/><circle cx="120" cy="194" r="4"/></g>
  </svg>
  <div class="chip"><i class="pins"></i>${robot()}</div>
  <div class="wm">${wordmark({ tag: true })}</div>
  <span class="silk">DMB-01 · REV A</span>
</div>`,
  css: `
.pcb{position:absolute;inset:10px;border-radius:20px;overflow:hidden;
  background:radial-gradient(circle,rgba(158,105,255,.16) 0 1px,transparent 1.5px) 0 0/16px 16px,linear-gradient(135deg,#140a2b,#0b0619 60%,#160b30);
  box-shadow:0 12px 30px rgba(0,0,0,.55),inset 0 0 0 1px rgba(158,105,255,.3)}
.traces{position:absolute;inset:0;width:100%;height:100%}
.traces path{fill:none;stroke-linecap:round;stroke-linejoin:round}
.dim path{stroke:#3a2470;stroke-width:3}
.pulse path{stroke:#f6e9ff;stroke-width:3;stroke-dasharray:9 191;stroke-dashoffset:9;filter:drop-shadow(0 0 3px #d283f2) drop-shadow(0 0 6px #9e69ff);animation:run 3s cubic-bezier(.5,0,.9,.6) infinite}
.p2 path{animation-delay:1.5s}
@keyframes run{from{stroke-dashoffset:9}to{stroke-dashoffset:-100}}
.pads circle{fill:#1b1033;stroke:#6b47b8;stroke-width:2}
.chip{position:absolute;left:70px;top:30px;width:160px;height:140px;border-radius:18px;display:grid;place-items:center;
  background:linear-gradient(160deg,#2a1856,#150a2e);box-shadow:inset 0 0 0 2px #5d37a8,0 0 0 4px rgba(93,55,168,.25);animation:chip 1.5s ease-out infinite}
@keyframes chip{0%{box-shadow:inset 0 0 0 2px #d283f2,0 0 0 4px rgba(210,131,242,.5),0 0 28px rgba(210,131,242,.65)}35%,100%{box-shadow:inset 0 0 0 2px #5d37a8,0 0 0 4px rgba(93,55,168,.25),0 0 0 rgba(0,0,0,0)}}
.pins{position:absolute;inset:-8px;pointer-events:none;
  background:repeating-linear-gradient(90deg,#8a6bc9 0 6px,transparent 6px 18px) 14px 0/calc(100% - 28px) 6px no-repeat,
    repeating-linear-gradient(90deg,#8a6bc9 0 6px,transparent 6px 18px) 14px 100%/calc(100% - 28px) 6px no-repeat,
    repeating-linear-gradient(0deg,#8a6bc9 0 6px,transparent 6px 18px) 0 14px/6px calc(100% - 28px) no-repeat,
    repeating-linear-gradient(0deg,#8a6bc9 0 6px,transparent 6px 18px) 100% 14px/6px calc(100% - 28px) no-repeat}
.chip svg{width:122px;height:auto;margin-top:4px}
.chip .r-led,.chip .r-tips{animation:flash 1.5s ease-out infinite}
@keyframes flash{0%{fill:#fff}40%,100%{fill:#d283f2}}
.chip .r-eye{animation:dm-blink 4s infinite}
.wm{position:absolute;left:262px;top:50%;transform:translateY(-50%)}
.wm svg{width:410px;color:#fff;animation:wglow 1.5s ease-out infinite}
@keyframes wglow{0%{filter:drop-shadow(0 0 8px rgba(210,131,242,.85))}40%,100%{filter:drop-shadow(0 0 2px rgba(158,105,255,.4))}}
.wm .w-tag{fill:#cdb8ff}
.wm .w-spark{fill:#ffb0f6;animation:dm-twinkle 3s ease-in-out infinite}
.silk{position:absolute;right:24px;top:40px;font:700 9px/1 ui-monospace,"Consolas","DejaVu Sans Mono",monospace;letter-spacing:.2em;color:#4b3383}
`,
};
