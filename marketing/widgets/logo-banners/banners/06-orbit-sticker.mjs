import { robot, pace, blink, wink, twinkle } from '../lib/parts.mjs';

export default {
  id: 'orbit-sticker',
  name: 'Orbit Sticker',
  idea: 'A round die-cut sticker for a corner. The name circles the robot on a slowly turning ring, a gradient border spins, and little sparks orbit around it.',
  w: 320, h: 320, minW: 180,
  html: () => `<div class="badge">
  <i class="halo"></i>
  <div class="disc">
    <svg class="ringtext" viewBox="0 0 300 300" aria-label="DomDimaBot Stream Companion">
      <defs><path id="orbit-c" d="M150,150 m-119,0 a119,119 0 1,1 238,0 a119,119 0 1,1 -238,0"/></defs>
      <text><textPath href="#orbit-c" textLength="728" lengthAdjust="spacing">DOMDIMABOT ✦ STREAM COMPANION ✦ DOMDIMABOT ✦ STREAM COMPANION ✦</textPath></text>
    </svg>
    <div class="core">${robot({ wink: true, tips: '#fff' })}</div>
  </div>
  <div class="orbit o1"><i class="star"><i></i></i></div>
  <div class="orbit o2"><i class="star"><i></i></i></div>
  <div class="orbit o3"><i class="star"><i></i></i></div>
</div>`,
  css: `
/* This badge moves on a 20 FPS grid. The stars orbit all the time and every step redraws the whole badge, so 30 would
   cost half as much again; 20 keeps the fastest star's steps about 5 px apart. The original -4.5 s orbit delay is a
   whole number of 20 FPS frames. */
.badge{position:absolute;inset:10px;border-radius:50%;box-shadow:0 14px 30px rgba(10,0,30,.55)}
/* The gradient border spins by turning the round element itself, which looks the same as turning its gradient. */
.halo{position:absolute;inset:0;border-radius:50%;background:conic-gradient(#f2fbff,#d283f2,#5d37a8,#9e69ff,#f2fbff);
  animation:turn 6s infinite;${pace(6, 'linear', 20)}}
.disc{position:absolute;inset:7px;border-radius:50%;background:radial-gradient(circle at 50% 35%,#2e1760,#150a2c 70%);box-shadow:inset 0 0 0 2px rgba(255,255,255,.08)}
.ringtext{position:absolute;inset:0;width:100%;height:100%;animation:turn 26s infinite;${pace(26, 'linear', 20)}}
.ringtext text{font:800 19px "Segoe UI",system-ui,-apple-system,Roboto,Arial,sans-serif;letter-spacing:.06em;fill:#f3ecff}
@keyframes turn{to{transform:rotate(360deg)}}
.core{position:absolute;inset:58px;border-radius:50%;display:grid;place-items:center;
  background:linear-gradient(180deg,#5d37a8,#d283f2);box-shadow:inset 0 3px 0 rgba(255,255,255,.25),inset 0 -6px 14px rgba(40,10,80,.45),0 0 0 3px rgba(255,255,255,.1)}
.core .dm-robot{width:132px;margin-top:4px;animation:bob 3.4s ease-in-out infinite;${pace(1.7, 'ease-in-out', 20)}}
.core .r-base{filter:drop-shadow(0 6px 6px rgba(30,0,60,.4))}
@keyframes bob{0%,100%{transform:translateY(2px) rotate(-3deg)}50%{transform:translateY(-4px) rotate(3deg)}}
.core .r-eye{animation:bl 4.2s infinite}
.core .r-wink{animation:wk 11s 2s infinite}
${blink('bl', 4.2, 20)}${wink('wk', 11, 20)}
.core .r-tip{animation:tips 2s ease-in-out infinite alternate;${pace(2, 'ease-in-out', 20)}}
@keyframes tips{to{opacity:1}}
.orbit{position:absolute;inset:-4px;border-radius:50%;animation:turn 9s infinite;${pace(9, 'linear', 20)}}
.o2{inset:30px;animation-duration:13s;animation-direction:reverse;${pace(13, 'linear', 20)}}
.o3{inset:-4px;animation-delay:-4.5s}
/* The star shape is a clip on a static child of the twinkling box. No glow filter: the clip cut it away, so it
   never showed. */
.star{position:absolute;left:50%;top:0;width:16px;height:16px;margin-left:-8px;animation:tw 1.8s ease-in-out infinite}
.star i{position:absolute;inset:0;background:#fff;clip-path:polygon(50% 0,62% 38%,100% 50%,62% 62%,50% 100%,38% 62%,0 50%,38% 38%)}
${twinkle('tw', 1.8, 20)}
.o2 .star{width:11px;height:11px;margin-left:-5px}.o2 .star i{background:#ffc6f6}
.o3 .star{width:10px;height:10px}.o3 .star i{background:#cfe9ff}
`,
};
