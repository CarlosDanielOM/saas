import { outline, wordmark, pace, twinkle } from '../lib/parts.mjs';

export default {
  id: 'neon-sign',
  name: 'Neon Sign',
  idea: 'A glowing neon tube sign on a dark wall: the robot outline buzzes in pink, the wordmark hums in violet, and every few seconds a tube flickers like a real sign.',
  w: 720, h: 200, minW: 420,
  html: () => `<div class="wall">
  <div class="board">
    <i class="spill s1"></i><i class="spill s2"></i>
    <i class="bolt" style="left:12px;top:12px"></i><i class="bolt" style="right:12px;top:12px"></i>
    <i class="bolt" style="left:12px;bottom:12px"></i><i class="bolt" style="right:12px;bottom:12px"></i>
    <div class="tube bot">${outline()}</div>
    <div class="tube word">${wordmark({ tag: true })}</div>
  </div>
</div>`,
  css: `
.wall{position:absolute;inset:0}
/* The board's rounded face is a static layer under it. The board itself clips its glows with a plain rectangle:
   a rounded clip around animated layers costs a masking pass on every frame, and nothing glows into the corners. */
.board{position:absolute;inset:10px;overflow:hidden;display:flex;align-items:center;gap:34px;padding:0 44px 0 48px}
.wall::before{content:"";position:absolute;inset:10px;border-radius:22px;
  background:
    repeating-linear-gradient(0deg,rgba(255,255,255,.025) 0 1px,transparent 1px 26px),
    repeating-linear-gradient(90deg,rgba(255,255,255,.02) 0 1px,transparent 1px 52px),
    radial-gradient(120% 160% at 30% 50%,#1e1036 0%,#0b0615 70%);
  box-shadow:inset 0 0 0 2px #2c1a4b,inset 0 0 50px rgba(0,0,0,.85),0 12px 30px rgba(0,0,0,.55)}
.bolt{position:absolute;width:9px;height:9px;border-radius:50%;background:radial-gradient(circle at 35% 35%,#a597c4,#3a2f52 70%);box-shadow:0 1px 1px #000}
/* The wall glow hums slowly over most of the board, so it changes 3.75 times a second (steps under 2% of its
   brightness), and both spills change on the same frames: each change redraws most of the board. */
.spill{position:absolute;border-radius:50%;pointer-events:none;animation:hum 3.2s ease-in-out infinite;${pace(1.6, 'ease-in-out', 3.75)}}
.spill.s1{left:10px;top:0;width:220px;height:180px;background:radial-gradient(closest-side,rgba(255,80,230,.35),transparent)}
.spill.s2{left:220px;top:0;width:470px;height:180px;background:radial-gradient(closest-side,rgba(130,90,255,.32),transparent);animation-delay:-1.6s}
@keyframes hum{0%,100%{opacity:.75}50%{opacity:1}}
.tube{position:relative}
/* The glow filters sit on static children; the flicker fades their wrappers, so the glow is drawn only once. */
.bot{animation:flick-a 11s linear infinite}
.bot svg{height:146px;width:auto;color:#ffe0fb;filter:drop-shadow(0 0 1.5px #fff) drop-shadow(0 0 6px #ff5ced) drop-shadow(0 0 16px #c43cff)}
.word .dm-word{width:410px;color:#f1ecff}
.word .w-main svg{filter:drop-shadow(0 0 1.5px #fff) drop-shadow(0 0 7px #8f6bff) drop-shadow(0 0 18px #6a3dff)}
.word .w-main{animation:flick-b 9s linear infinite}
/* The spark's wide glow is a soft gradient in its box: a blurred glow would make the turning layer, and every
   redraw around it, several times larger. */
.word .w-spark-box svg{filter:drop-shadow(0 0 1.5px #fff)}
.word .w-spark-box::before{content:"";position:absolute;inset:-40%;border-radius:50%;
  background:radial-gradient(closest-side,rgba(255,210,255,.45) 18%,rgba(143,107,255,.32) 48%,transparent)}
.word .w-tag{fill:#ffc4f8}
.word .w-spark{fill:#ffb0f6}
.word .w-spark-box{animation:tw 2.6s ease-in-out infinite,flick-b 9s linear infinite}
${twinkle('tw', 2.6)}
/* The sign never goes dark: the lowest flicker keeps the logo at 55% so it stays readable. */
@keyframes flick-a{0%,100%{opacity:1}61%{opacity:1}62%{opacity:.55}63%{opacity:1}64.5%{opacity:.6}66%{opacity:1}}
@keyframes flick-b{0%,100%{opacity:1}12%{opacity:1}13%{opacity:.6}13.6%{opacity:1}14.4%{opacity:.55}15.5%{opacity:1}80%{opacity:1}80.6%{opacity:.7}81.2%{opacity:1}}
`,
};
