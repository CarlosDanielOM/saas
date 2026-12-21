import { robot, wordmark, pace, blink, twinkle } from '../lib/parts.mjs';

// Pink and cyan copies of the wordmark for the glitch: each is a static slice that only turns on for its moment.
const SLICES = [
  ['r', '#ff3fd8', 'translate(-6px,0)', 'inset(8% 0 58% 0)', 1], ['r', '#ff3fd8', 'translate(5px,1px)', 'inset(55% 0 12% 0)', 2],
  ['r', '#ff3fd8', 'translate(-3px,0)', 'inset(30% 0 35% 0)', 3], ['c', '#3ff2ff', 'translate(6px,0)', 'inset(40% 0 30% 0)', 1],
  ['c', '#3ff2ff', 'translate(-5px,-1px)', 'inset(0 0 70% 0)', 2], ['c', '#3ff2ff', 'translate(4px,0)', 'inset(62% 0 0 0)', 3],
];
const word = (fill) => `<svg viewBox="0 0 1562 158"><use href="#dm-letters" fill="${fill}"/><use href="#dm-spark" fill="${fill}"/></svg>`;
// The robot's glow and its glitch colours are silhouettes behind it, so the glitch swaps them with opacity.
const silhouette = (cls, fill) => `<svg class="${cls}" viewBox="0 0 685 602" aria-hidden="true"><use href="#dm-silhouette" fill="${fill}"/></svg>`;

export default {
  id: 'arcade-crt',
  name: 'Arcade CRT',
  idea: 'A retro arcade screen with scanlines and a rolling glow. Every few seconds the logo glitches into pink and cyan, and a terminal line types "stream companion online".',
  w: 640, h: 220, minW: 400,
  html: () => `<div class="cab"><div class="screen">
  <div class="hud"><span>1UP</span><span class="blink">CREDIT 99</span></div>
  <div class="content">
    <div class="bot">${robot({ tips: '#7ef9ff', extra: silhouette('glow', '#000') + silhouette('rgb c', '#3ff2ff') + silhouette('rgb r', '#ff3fd8') })}</div>
    <div class="right">
      <div class="wm"><div class="layer base">${wordmark({ tag: false })}</div>${SLICES.map(([k, fill, , , n]) => `<div class="layer ${k}${n}" aria-hidden="true">${word(fill)}</div>`).join('')}</div>
      <div class="type"><span class="tmask"><span class="ttxt">&gt; stream companion online</span></span><i class="tcur"></i></div>
    </div>
  </div>
  <i class="dim"></i><i class="scan"></i>
  <i class="rollc m"><i class="roll"></i></i><i class="rollc l"><i class="roll"></i></i><i class="rollc r"><i class="roll"></i></i><i class="vig"></i>
</div></div>`,
  css: `
/* This screen moves on a 20 FPS grid: its cursor, antenna and CREDIT steps (every 0.4, 0.45 and 0.7 s) land on it,
   and nothing here moves fast. */
.cab{position:absolute;inset:12px;border-radius:30px;padding:10px;background:linear-gradient(180deg,#3a2a58,#1a1228);box-shadow:0 12px 30px rgba(0,0,0,.55),inset 0 1px 0 rgba(255,255,255,.15)}
/* The screen does not clip: a rounded clip around animated layers costs two masking passes on every frame. Its
   full-size layers round their own corners instead, and the roll band runs in plain rectangles that stay clear of
   the rounded corners. */
.screen{position:relative;height:100%;border-radius:22px/26px;
  background:radial-gradient(130% 120% at 50% 45%,#22123d 0%,#0d0719 60%,#05030a 100%);box-shadow:inset 0 0 30px rgba(0,0,0,.9)}
.content{position:absolute;inset:0;display:flex;align-items:center;gap:24px;padding:6px 34px 0}
/* CRT flicker: the content used to fade to 96.5%; a copy of the screen background fading in to 3.5% over it gives the
   same picture without regrouping the content. */
.dim{position:absolute;inset:0;border-radius:inherit;pointer-events:none;opacity:0;background:radial-gradient(130% 120% at 50% 45%,#22123d 0%,#0d0719 60%,#05030a 100%);
  animation:crt 4s steps(2) infinite}
@keyframes crt{0%,100%{opacity:0}50%{opacity:.035}}
.bot .dm-robot{height:118px;animation:bglitch 6s steps(1) infinite}
.bot .glow,.bot .rgb{position:absolute;inset:0;width:100%;height:100%}
.bot .glow{filter:drop-shadow(0 0 10px rgba(158,105,255,.55));animation:glow 6s steps(1) infinite}
.bot .rgb{opacity:0;animation:rgb 6s steps(1) infinite}
.bot .r{transform:translateX(3px)}.bot .c{transform:translateX(-3px)}
@keyframes bglitch{0%,90%,95%,100%{transform:none}91%{transform:translateX(-4px) skewX(6deg)}93%{transform:translateX(3px)}}
@keyframes glow{0%,90%{opacity:1}91%{opacity:0}95%,100%{opacity:1}}
@keyframes rgb{0%,90%{opacity:0}91%{opacity:1}95%,100%{opacity:0}}
.bot .r-eye{animation:bl 3.6s infinite}
${blink('bl', 3.6, 20)}
.bot .r-tip{animation:tips .9s steps(1) infinite}
@keyframes tips{50%{opacity:1}}
.right{display:flex;flex-direction:column;gap:12px}
.wm{position:relative;width:360px}
.layer.base .dm-word{width:360px;color:#f6eeff}
.layer.base svg{filter:drop-shadow(0 0 6px rgba(180,138,253,.9))}
.layer.base .w-spark{fill:#ff9cf2}
.layer.base .w-spark-box{animation:tw 2s ease-in-out infinite}
${twinkle('tw', 2, 20)}
.layer.base{animation:gb 6s steps(1) infinite}
@keyframes gb{0%,90%,93.5%,100%{transform:none}91%{transform:translateX(3px) skewX(-6deg)}92%{transform:translateX(-2px)}}
${SLICES.map(([k, , t, clip, n]) => `.${k}${n}{position:absolute;inset:0;mix-blend-mode:screen;opacity:0;animation:slice${n} 6s steps(1) infinite}.${k}${n} svg{transform:${t};clip-path:${clip}}`).join('\n')}
.layer svg{width:360px}
@keyframes slice1{0%,90%{opacity:0}90.5%{opacity:.9}91.5%,100%{opacity:0}}
@keyframes slice2{0%,91%{opacity:0}91.5%{opacity:.9}92.5%,100%{opacity:0}}
@keyframes slice3{0%,92%{opacity:0}92.5%{opacity:.9}93.5%,100%{opacity:0}}
/* Typing: a mask slides open over the line (the line slides back the same distance, so it stays put) and the cursor
   follows, one character at a time. */
.type{position:relative;height:18px;font:600 17px/17px ui-monospace,"Cascadia Mono","Consolas","DejaVu Sans Mono",monospace;color:#d8b8ff;text-shadow:0 0 6px rgba(210,131,242,.8)}
.tmask{position:absolute;left:0;top:.5px;width:25ch;height:17px;overflow:hidden;animation:tmask 8s steps(25,end) infinite}
.ttxt{display:block;white-space:nowrap;animation:ttxt 8s steps(25,end) infinite}
.tcur{position:absolute;left:2px;top:0;width:10px;height:18px;background:#d8b8ff;box-shadow:0 0 6px #d283f2;animation:tcur 8s steps(25,end) infinite,cur .8s steps(1) infinite}
@keyframes tmask{0%,95%,100%{transform:translateX(-25ch)}35%,85%{transform:none}}
@keyframes ttxt{0%,95%,100%{transform:translateX(25ch)}35%,85%{transform:none}}
@keyframes tcur{0%,95%,100%{transform:none}35%,85%{transform:translateX(25ch)}}
@keyframes cur{50%{opacity:0}}
.hud{position:absolute;left:26px;right:26px;top:13px;display:flex;justify-content:space-between;font:700 11px/1 ui-monospace,"Consolas","DejaVu Sans Mono",monospace;letter-spacing:.2em;color:#9e69ff;z-index:1}
.blink{animation:cur 1.4s steps(1) infinite;color:#ff9cf2}
.scan{position:absolute;inset:0;border-radius:inherit;pointer-events:none;background:repeating-linear-gradient(0deg,rgba(0,0,0,.3) 0 2px,transparent 2px 4px)}
/* The roll is a faint 8% band drifting down, so 10 steps a second are enough. */
.rollc{position:absolute;overflow:hidden;pointer-events:none}
.rollc.m{inset:0 22px}.rollc.l{left:0;width:22px;top:26px;bottom:26px}.rollc.r{right:0;width:22px;top:26px;bottom:26px}
.rollc.l .roll,.rollc.r .roll{top:-86px}
.roll{position:absolute;left:0;right:0;height:60px;top:-60px;background:linear-gradient(transparent,rgba(190,150,255,.08),transparent);animation:roll 7s infinite;${pace(7, 'linear', 10)}}
@keyframes roll{to{transform:translateY(300px)}}
.vig{position:absolute;inset:0;pointer-events:none;border-radius:inherit;box-shadow:inset 0 0 60px rgba(0,0,0,.75);background:radial-gradient(120% 100% at 50% 0%,rgba(255,255,255,.06),transparent 45%)}
`,
};
