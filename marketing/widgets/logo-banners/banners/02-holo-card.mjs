import { robot, wordmark } from '../lib/parts.mjs';

export default {
  id: 'holo-card',
  name: 'Holo Foil Card',
  idea: 'A collectible trading card that slowly tilts in 3D. Rainbow foil shifts with the angle, a glare sweeps across, and the robot floats above the card.',
  w: 520, h: 210, minW: 340,
  html: () => `<div class="scene"><div class="card">
  <div class="face"><i class="foil"></i><i class="dots"></i><i class="glare"></i></div>
  <div class="content">
    <div class="bot">${robot()}</div>
    <div class="txt"><div class="kicker">Powered by</div>${wordmark({ tag: true })}</div>
  </div>
</div></div>`,
  css: `
.scene{position:absolute;inset:0;perspective:900px;display:grid;place-items:center}
.card{position:relative;width:480px;height:170px;transform-style:preserve-3d;animation:tilt 8s ease-in-out infinite}
@keyframes tilt{0%,100%{transform:rotateY(-11deg) rotateX(5deg)}50%{transform:rotateY(11deg) rotateX(-5deg)}}
.face{position:absolute;inset:0;border-radius:20px;overflow:hidden;
  background:linear-gradient(135deg,#2c1754 0%,#170b2e 55%,#2d1556 100%);
  box-shadow:0 22px 40px -8px rgba(18,0,46,.7),inset 0 0 0 1px rgba(255,255,255,.14)}
.face::after{content:"";position:absolute;inset:0;border-radius:20px;padding:2px;
  background:linear-gradient(120deg,#ff9cf2,#9e69ff 30%,#7fe3ff 55%,#ffe9a6 75%,#ff9cf2);
  -webkit-mask:linear-gradient(#000 0 0) content-box,linear-gradient(#000 0 0);-webkit-mask-composite:xor;mask-composite:exclude;opacity:.85}
.foil{position:absolute;inset:-60% -80%;mix-blend-mode:color-dodge;opacity:.38;
  background:linear-gradient(115deg,transparent 22%,#ff6ee6 32%,#6fd8ff 40%,#b77dff 48%,#ffe08a 56%,transparent 66%);
  animation:foil 8s ease-in-out infinite}
@keyframes foil{0%,100%{transform:translateX(-22%)}50%{transform:translateX(22%)}}
.dots{position:absolute;inset:0;opacity:.35;mix-blend-mode:screen;
  background:repeating-linear-gradient(60deg,rgba(255,255,255,.07) 0 1px,transparent 1px 7px),
    radial-gradient(circle,rgba(255,255,255,.9) 0 1px,transparent 1.5px) 0 0/23px 19px}
.glare{position:absolute;top:-60%;bottom:-60%;width:90px;left:-160px;transform:rotate(18deg);
  background:linear-gradient(90deg,transparent,rgba(255,255,255,.6),transparent);animation:glare 5s ease-in-out infinite}
@keyframes glare{0%,55%{left:-160px}85%,100%{left:620px}}
.content{position:absolute;inset:0;display:flex;align-items:center;gap:20px;padding:0 26px 0 22px;transform:translateZ(36px)}
.bot svg{height:128px;width:auto;filter:drop-shadow(0 10px 10px rgba(10,0,30,.55));animation:float 4s ease-in-out infinite}
.bot .r-eye{animation:dm-blink 4.5s infinite}
.bot .r-eye-r{animation:dm-blink 4.5s infinite,dm-wink 13s 3s infinite}
.bot .r-led{animation:led 2s ease-in-out infinite}
@keyframes led{50%{fill:#fff}}
@keyframes float{0%,100%{transform:translateY(0) rotate(-2deg)}50%{transform:translateY(-6px) rotate(2deg)}}
.kicker{font-size:12px;font-weight:700;letter-spacing:.38em;text-transform:uppercase;color:#cdb8ff;margin:0 0 8px 3px}
.txt svg{width:262px;color:#fff;filter:drop-shadow(0 2px 6px rgba(20,0,50,.6))}
.txt .w-tag{fill:#e4d6ff}
.txt .w-spark{fill:#ffb7f5;animation:dm-twinkle 3s ease-in-out infinite}
`,
};
