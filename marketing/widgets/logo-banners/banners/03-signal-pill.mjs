import { robot, wordmark, pace, keyframes, blink, twinkle, FAST } from '../lib/parts.mjs';

export default {
  id: 'signal-pill',
  name: 'Signal Pill',
  idea: 'A compact "on air" capsule. Signal rings pulse out of the robot like a broadcast beacon, its LED and antenna tips blink, and a light sweeps along the pill.',
  w: 440, h: 120, minW: 300,
  html: () => `<div class="pill">
  <div class="beacon"><i class="ring"></i><i class="ring"></i><i class="ring"></i><div class="disc">${robot({ led: '#ff5ca8', tips: '#fff' })}</div></div>
  <div class="txt"><div class="kicker"><i class="dot"></i>Powered by</div>${wordmark({ tag: false })}</div>
  <i class="sheen"></i>
</div>`,
  css: `
.pill{position:absolute;left:8px;right:8px;top:14px;bottom:14px;border-radius:999px;display:flex;align-items:center;gap:18px;padding:0 30px 0 8px;
  background:linear-gradient(90deg,#2d1659,#170a30 70%,#1f0e40);
  box-shadow:0 10px 24px rgba(0,0,0,.45),inset 0 0 0 1.5px rgba(180,138,253,.5),inset 0 1px 0 rgba(255,255,255,.18)}
/* The sheen sweep is a short eye-catcher: 30 steps a second. */
.sheen{position:absolute;inset:0;border-radius:999px;overflow:hidden;pointer-events:none}
.sheen::before{content:"";position:absolute;top:0;bottom:0;width:70px;left:-90px;transform:translateX(0) skewX(-20deg);
  background:linear-gradient(90deg,transparent,rgba(255,255,255,.22),transparent);animation:sweep 7s ease-in-out infinite}
${keyframes('sweep', 7, [[0, 'transform:translateX(0) skewX(-20deg)'], [70, 'transform:translateX(0) skewX(-20deg)'], [100, 'transform:translateX(550px) skewX(-20deg)']], 'ease-in-out', FAST)}
.beacon{position:relative;width:76px;height:76px;flex:none}
.disc{position:absolute;inset:0;border-radius:50%;display:grid;place-items:center;
  background:radial-gradient(circle at 40% 30%,#8c5be0,#5d37a8 60%,#40266e);box-shadow:inset 0 0 0 2px rgba(255,255,255,.2),0 4px 10px rgba(0,0,0,.4)}
.disc .dm-robot{width:58px;margin-top:2px}
.ring{position:absolute;inset:0;border-radius:50%;border:2px solid #d283f2;opacity:0;animation:ring 2.4s cubic-bezier(.2,.6,.3,1) infinite;${pace(2.4, [0.2, 0.6, 0.3, 1])}}
.ring:nth-child(2){animation-delay:.8s}.ring:nth-child(3){animation-delay:1.6s}
@keyframes ring{0%{transform:scale(1);opacity:.85}100%{transform:scale(1.42);opacity:0}}
.disc .r-led{animation:led 2.4s steps(1) infinite}
@keyframes led{0%{opacity:1}41.66%,100%{opacity:0}}
.disc .r-tip{animation:tips 1.2s ease-in-out infinite alternate;${pace(1.2)}}
@keyframes tips{to{opacity:1}}
.disc .r-eye{animation:bl 5s infinite}
${blink('bl', 5)}
.kicker{display:flex;align-items:center;gap:8px;font-size:11px;font-weight:700;letter-spacing:.34em;text-transform:uppercase;color:#cdb8ff;margin:0 0 7px 2px}
/* The live dot's pulse was a growing box-shadow; a scaled copy behind it draws the same ring on the compositor. */
.dot{position:relative;width:8px;height:8px;border-radius:50%;background:#ff5ca8}
.dot::after{content:"";position:absolute;inset:0;border-radius:50%;background:#ff5ca8;opacity:0;animation:dot 1.6s ease-out infinite;${pace(1.6, 'ease-out')}}
@keyframes dot{0%{transform:scale(1);opacity:.7}100%{transform:scale(3);opacity:0}}
.txt .dm-word{width:270px;color:#fff}
.txt .w-spark{fill:#ffb0f6}
.txt .w-spark-box{animation:tw 2.4s ease-in-out infinite}
${twinkle('tw', 2.4)}
`,
};
