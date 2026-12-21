import { robot, wordmark } from '../lib/parts.mjs';

export default {
  id: 'arcade-crt',
  name: 'Arcade CRT',
  idea: 'A retro arcade screen with scanlines and a rolling glow. Every few seconds the logo glitches into pink and cyan, and a terminal line types "stream companion online".',
  w: 640, h: 220, minW: 400,
  html: () => {
    const wm = wordmark({ tag: false });
    return `<div class="cab"><div class="screen">
  <div class="hud"><span>1UP</span><span class="blink">CREDIT 99</span></div>
  <div class="content">
    <div class="bot">${robot()}</div>
    <div class="right">
      <div class="wm"><div class="layer base">${wm}</div><div class="layer r" aria-hidden="true">${wm}</div><div class="layer c" aria-hidden="true">${wm}</div></div>
      <div class="type"><span>&gt; stream companion online</span></div>
    </div>
  </div>
  <i class="scan"></i><i class="roll"></i><i class="vig"></i>
</div></div>`;
  },
  css: `
.cab{position:absolute;inset:12px;border-radius:30px;padding:10px;background:linear-gradient(180deg,#3a2a58,#1a1228);box-shadow:0 12px 30px rgba(0,0,0,.55),inset 0 1px 0 rgba(255,255,255,.15)}
.screen{position:relative;height:100%;border-radius:22px/26px;overflow:hidden;
  background:radial-gradient(130% 120% at 50% 45%,#22123d 0%,#0d0719 60%,#05030a 100%);box-shadow:inset 0 0 30px rgba(0,0,0,.9)}
.content{position:absolute;inset:0;display:flex;align-items:center;gap:24px;padding:6px 34px 0;animation:crt 4s steps(2) infinite}
@keyframes crt{0%{opacity:1}50%{opacity:.965}}
.bot svg{height:118px;width:auto;filter:drop-shadow(0 0 10px rgba(158,105,255,.55));animation:bglitch 6s steps(1) infinite}
.bot .r-eye{animation:dm-blink 3.6s infinite}
.bot .r-tips{animation:tips .9s steps(1) infinite}
@keyframes tips{50%{fill:#7ef9ff}}
@keyframes bglitch{0%,90%,95%,100%{transform:none;filter:drop-shadow(0 0 10px rgba(158,105,255,.55))}91%{transform:translateX(-4px) skewX(6deg);filter:drop-shadow(3px 0 0 #ff3fd8) drop-shadow(-3px 0 0 #3ff2ff)}93%{transform:translateX(3px)}}
.right{display:flex;flex-direction:column;gap:12px}
.wm{position:relative;width:360px}
.layer svg{width:360px}
.layer.base svg{color:#f6eeff;filter:drop-shadow(0 0 6px rgba(180,138,253,.9))}
.layer.base .w-spark{fill:#ff9cf2;animation:dm-twinkle 2s ease-in-out infinite}
.layer.r,.layer.c{position:absolute;inset:0;mix-blend-mode:screen;opacity:0}
.layer.r svg{color:#ff3fd8}.layer.c svg{color:#3ff2ff}
.layer.r{animation:gr 6s steps(1) infinite}.layer.c{animation:gc 6s steps(1) infinite}
.layer.base{animation:gb 6s steps(1) infinite}
@keyframes gr{0%,90%{opacity:0;transform:none}90.5%{opacity:.9;transform:translate(-6px,0);clip-path:inset(8% 0 58% 0)}91.5%{transform:translate(5px,1px);clip-path:inset(55% 0 12% 0)}92.5%{transform:translate(-3px,0);clip-path:inset(30% 0 35% 0)}93.5%,100%{opacity:0;transform:none;clip-path:none}}
@keyframes gc{0%,90%{opacity:0;transform:none}90.5%{opacity:.9;transform:translate(6px,0);clip-path:inset(40% 0 30% 0)}91.5%{transform:translate(-5px,-1px);clip-path:inset(0 0 70% 0)}92.5%{transform:translate(4px,0);clip-path:inset(62% 0 0 0)}93.5%,100%{opacity:0;transform:none;clip-path:none}}
@keyframes gb{0%,90%,93.5%,100%{transform:none}91%{transform:translateX(3px) skewX(-6deg)}92%{transform:translateX(-2px)}}
.type{font:600 17px/1 ui-monospace,"Cascadia Mono","Consolas","DejaVu Sans Mono",monospace;color:#d8b8ff;text-shadow:0 0 6px rgba(210,131,242,.8);display:flex;align-items:center}
.type span{display:inline-block;overflow:hidden;white-space:nowrap;width:0;animation:type 8s steps(25,end) infinite}
.type::after{content:"";width:10px;height:18px;margin-left:2px;background:#d8b8ff;box-shadow:0 0 6px #d283f2;animation:cur .8s steps(1) infinite}
@keyframes type{0%{width:0}35%,85%{width:25ch}95%,100%{width:0}}
@keyframes cur{50%{opacity:0}}
.hud{position:absolute;left:26px;right:26px;top:13px;display:flex;justify-content:space-between;font:700 11px/1 ui-monospace,"Consolas","DejaVu Sans Mono",monospace;letter-spacing:.2em;color:#9e69ff;z-index:1}
.blink{animation:cur 1.4s steps(1) infinite;color:#ff9cf2}
.scan{position:absolute;inset:0;pointer-events:none;background:repeating-linear-gradient(0deg,rgba(0,0,0,.3) 0 2px,transparent 2px 4px)}
.roll{position:absolute;left:0;right:0;height:60px;top:-60px;background:linear-gradient(transparent,rgba(190,150,255,.08),transparent);animation:roll 7s linear infinite}
@keyframes roll{to{transform:translateY(300px)}}
.vig{position:absolute;inset:0;pointer-events:none;border-radius:inherit;box-shadow:inset 0 0 60px rgba(0,0,0,.75);background:radial-gradient(120% 100% at 50% 0%,rgba(255,255,255,.06),transparent 45%)}
`,
};
