import { robot } from '../lib/parts.mjs';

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
      <text><textPath href="#orbit-c" textLength="745" lengthAdjust="spacing">DOMDIMABOT ✦ STREAM COMPANION ✦ DOMDIMABOT ✦ STREAM COMPANION ✦</textPath></text>
    </svg>
    <div class="core">${robot()}</div>
  </div>
  <div class="orbit o1"><i class="star"></i></div>
  <div class="orbit o2"><i class="star"></i></div>
  <div class="orbit o3"><i class="star"></i></div>
</div>`,
  css: `
@property --a{syntax:"<angle>";inherits:false;initial-value:0deg}
.badge{position:absolute;inset:10px;border-radius:50%}
.halo{position:absolute;inset:0;border-radius:50%;padding:6px;background:conic-gradient(from var(--a),#f2fbff,#d283f2,#5d37a8,#9e69ff,#f2fbff);
  animation:spin 6s linear infinite;box-shadow:0 14px 30px rgba(10,0,30,.55)}
@keyframes spin{to{--a:360deg}}
.disc{position:absolute;inset:7px;border-radius:50%;background:radial-gradient(circle at 50% 35%,#2e1760,#150a2c 70%);box-shadow:inset 0 0 0 2px rgba(255,255,255,.08)}
.ringtext{position:absolute;inset:0;width:100%;height:100%;animation:turn 26s linear infinite}
.ringtext text{font:800 19px "Segoe UI",system-ui,-apple-system,Roboto,Arial,sans-serif;letter-spacing:.06em;fill:#f3ecff}
@keyframes turn{to{transform:rotate(360deg)}}
.core{position:absolute;inset:58px;border-radius:50%;display:grid;place-items:center;
  background:linear-gradient(180deg,#5d37a8,#d283f2);box-shadow:inset 0 3px 0 rgba(255,255,255,.25),inset 0 -6px 14px rgba(40,10,80,.45),0 0 0 3px rgba(255,255,255,.1)}
.core svg{width:132px;height:auto;margin-top:4px;filter:drop-shadow(0 6px 6px rgba(30,0,60,.4));animation:bob 3.4s ease-in-out infinite}
@keyframes bob{0%,100%{transform:translateY(2px) rotate(-3deg)}50%{transform:translateY(-4px) rotate(3deg)}}
.core .r-eye{animation:dm-blink 4.2s infinite}
.core .r-eye-r{animation:dm-blink 4.2s infinite,dm-wink 11s 2s infinite}
.core .r-tips{animation:tips 2s ease-in-out infinite alternate}
@keyframes tips{to{fill:#fff}}
.orbit{position:absolute;inset:-4px;border-radius:50%;animation:turn 9s linear infinite}
.o2{inset:30px;animation-duration:13s;animation-direction:reverse}
.o3{inset:-4px;animation-duration:9s;animation-delay:-4.5s}
.star{position:absolute;left:50%;top:0;width:16px;height:16px;margin-left:-8px;background:#fff;
  clip-path:polygon(50% 0,62% 38%,100% 50%,62% 62%,50% 100%,38% 62%,0 50%,38% 38%);filter:drop-shadow(0 0 4px #ffb0f6);animation:dm-twinkle 1.8s ease-in-out infinite}
.o2 .star{width:11px;height:11px;margin-left:-5px;background:#ffc6f6}
.o3 .star{width:10px;height:10px;background:#cfe9ff}
`,
};
