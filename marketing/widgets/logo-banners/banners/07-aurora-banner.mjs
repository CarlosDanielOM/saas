import { robot, wordmark, SPARK } from '../lib/parts.mjs';

// Flare position over the wordmark spark, as a share of the 560 px wide wordmark (viewBox 1562 x 295).
const fx = (SPARK.x / 1562) * 100;
const fy = (SPARK.y / 295) * 100;

export default {
  id: 'aurora-banner',
  name: 'Aurora Banner',
  idea: 'A wide banner with a slow aurora of purple, pink and blue light behind the logo. Stars twinkle, the robot bobs, and the spark in the O flashes a lens flare.',
  w: 900, h: 210, minW: 520,
  html: () => `<div class="ban">
  <div class="sky"><i class="blob a"></i><i class="blob b"></i><i class="blob c"></i><i class="blob d"></i></div>
  <i class="stars s1"></i><i class="stars s2"></i><i class="grain"></i>
  <div class="row">
    <div class="bot">${robot()}<i class="shadow"></i></div>
    <div class="wm">${wordmark({ tag: true })}<i class="flare"></i></div>
  </div>
</div>`,
  css: `
.ban{position:absolute;inset:10px;border-radius:26px;overflow:hidden;background:#12062a;box-shadow:0 14px 34px rgba(8,0,24,.6),inset 0 0 0 1px rgba(255,255,255,.12)}
.sky{position:absolute;inset:0}
.blob{position:absolute;width:460px;height:460px;border-radius:50%;opacity:.9}
.a{left:-120px;top:-210px;background:radial-gradient(closest-side,rgba(123,63,228,.95),transparent);animation:da 16s ease-in-out infinite alternate}
.b{left:260px;top:-120px;background:radial-gradient(closest-side,rgba(210,131,242,.8),transparent);animation:db 19s ease-in-out infinite alternate}
.c{left:520px;top:-260px;background:radial-gradient(closest-side,rgba(79,140,255,.65),transparent);animation:dc 14s ease-in-out infinite alternate}
.d{left:600px;top:20px;background:radial-gradient(closest-side,rgba(255,110,200,.55),transparent);animation:dd 21s ease-in-out infinite alternate}
@keyframes da{to{transform:translate(220px,90px) scale(1.15)}}
@keyframes db{to{transform:translate(-200px,60px) scale(.85)}}
@keyframes dc{to{transform:translate(-160px,140px) scale(1.2)}}
@keyframes dd{to{transform:translate(-320px,-90px) scale(1.1)}}
.stars{position:absolute;inset:0;animation:tw 3.4s ease-in-out infinite alternate}
.s1{background:radial-gradient(circle,#fff 0 1px,transparent 1.6px) 0 0/97px 61px}
.s2{background:radial-gradient(circle,#ffd9fb 0 1.2px,transparent 1.8px) 40px 25px/131px 83px;animation-delay:-1.7s}
@keyframes tw{from{opacity:.15}to{opacity:.8}}
.grain{position:absolute;inset:0;opacity:.18;mix-blend-mode:overlay;background:repeating-radial-gradient(circle at 30% 40%,#fff 0 1px,transparent 1px 3px)}
.row{position:absolute;inset:0;display:flex;align-items:center;gap:34px;padding:0 50px 0 56px}
.bot{position:relative}
.bot svg{height:150px;width:auto;position:relative;z-index:1;filter:drop-shadow(0 8px 12px rgba(20,0,50,.45));animation:bob 3.6s ease-in-out infinite}
.bot .r-eye{animation:dm-blink 4.4s infinite}
.bot .r-led{animation:led 1.8s ease-in-out infinite alternate}
@keyframes led{to{fill:#fff}}
.shadow{position:absolute;left:18%;right:18%;bottom:-10px;height:12px;border-radius:50%;background:rgba(10,0,30,.5);animation:sh 3.6s ease-in-out infinite}
@keyframes bob{50%{transform:translateY(-9px)}}
@keyframes sh{50%{transform:scaleX(.8);opacity:.6}}
.wm{position:relative;width:560px}
.wm svg{width:560px;color:#fff;filter:drop-shadow(0 4px 18px rgba(40,0,90,.55))}
.wm .w-tag{fill:#f0e2ff}
.wm .w-spark{fill:#ffe1fb;animation:spark 5s ease-in-out infinite}
@keyframes spark{0%,70%,100%{transform:none}80%{transform:scale(1.35) rotate(90deg)}}
.flare{position:absolute;left:${fx.toFixed(2)}%;top:${fy.toFixed(2)}%;width:0;height:0;pointer-events:none}
.flare::before,.flare::after{content:"";position:absolute;left:-90px;top:-1.5px;width:180px;height:3px;border-radius:3px;
  background:linear-gradient(90deg,transparent,#fff,transparent);opacity:0;animation:flare 5s ease-in-out infinite}
.flare::after{transform:rotate(90deg);width:120px;left:-60px}
@keyframes flare{0%,70%,100%{opacity:0;scale:.2}80%{opacity:1;scale:1}90%{opacity:0;scale:1.2}}
`,
};
