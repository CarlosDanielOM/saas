import { robot, wordmarkInner } from '../lib/parts.mjs';

export default {
  id: 'luxe-glass',
  name: 'Luxe Glass',
  idea: 'A quiet, premium capsule for streamers who hate clutter: black glass, a slowly circling gradient edge, and a metallic shine that glides over the wordmark.',
  w: 600, h: 150, minW: 380,
  html: () => `<div class="cap"><div class="inner">
  <div class="gem">${robot()}</div>
  <svg class="wm" viewBox="0 0 1562 295" role="img" aria-label="DomDimaBot Stream Companion">
    <defs>
      <linearGradient id="lx-metal" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#ffffff"/><stop offset=".55" stop-color="#e3d6ff"/><stop offset="1" stop-color="#a98ce8"/></linearGradient>
      <linearGradient id="lx-shine" x1="0" y1="0" x2="1" y2="0">
        <stop offset="0" stop-color="#fff" stop-opacity="0"/><stop offset=".45" stop-color="#fff" stop-opacity="0"/>
        <stop offset=".5" stop-color="#fff" stop-opacity="1"/><stop offset=".55" stop-color="#fff" stop-opacity="0"/><stop offset="1" stop-color="#fff" stop-opacity="0"/>
        <animateTransform attributeName="gradientTransform" type="translate" values="-1 0;-1 0;1 0" keyTimes="0;.55;1" dur="6s" repeatCount="indefinite"/>
      </linearGradient>
    </defs>
    <g class="base">${wordmarkInner({ tag: true, fill: 'url(#lx-metal)' })}</g>
    <g class="shine">${wordmarkInner({ tag: false, fill: 'url(#lx-shine)' })}</g>
  </svg>
</div></div>`,
  css: `
@property --a{syntax:"<angle>";inherits:false;initial-value:0deg}
.cap{position:absolute;left:12px;right:12px;top:18px;bottom:18px;border-radius:999px;padding:2px;
  background:conic-gradient(from var(--a),#40266e,#9e69ff,#f2fbff,#d283f2,#40266e 60%,#40266e);animation:spin 7s linear infinite;
  box-shadow:0 14px 30px rgba(0,0,0,.55)}
@keyframes spin{to{--a:360deg}}
.inner{position:relative;height:100%;border-radius:999px;overflow:hidden;display:flex;align-items:center;gap:24px;padding:0 40px 0 10px;
  background:linear-gradient(180deg,#1b1330 0%,#0a0712 60%,#06040b 100%)}
.inner::before{content:"";position:absolute;left:8%;right:8%;top:-40%;height:70%;border-radius:50%;background:radial-gradient(closest-side,rgba(255,255,255,.12),transparent);pointer-events:none}
.gem{position:relative;width:94px;height:94px;flex:none;border-radius:50%;display:grid;place-items:center;
  background:radial-gradient(circle at 35% 25%,#a77cf0,#5d37a8 55%,#2c1756);box-shadow:inset 0 2px 2px rgba(255,255,255,.35),inset 0 -6px 12px rgba(0,0,0,.4),0 0 18px rgba(158,105,255,.35)}
.gem svg{width:70px;height:auto;margin-top:3px}
.gem .r-eye{animation:dm-blink 5.5s infinite}
.gem .r-led{animation:led 3s ease-in-out infinite}
@keyframes led{50%{fill:#fff}}
.wm{width:400px;height:auto}
.wm .w-spark{transform-box:fill-box;transform-origin:center;animation:glint 6s ease-in-out infinite}
@keyframes glint{0%,80%,100%{transform:none}88%{transform:scale(1.3) rotate(45deg)}}
`,
};
