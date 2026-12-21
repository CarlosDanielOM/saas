import { robot, wordmark, pace, keyframes, blink, twinkle, FAST } from '../lib/parts.mjs';

export default {
  id: 'lower-third',
  name: 'Lower Third Ticker',
  idea: 'A broadcast-style lower third. The logo stays put while three short lines rotate beside it, with a progress line and a shine across the purple slab.',
  w: 960, h: 120, minW: 640,
  html: () => `<div class="bar">
  <div class="slab"><i class="shine"></i></div>
  <div class="mascot">${robot({ led: '#fff' })}</div>
  <div class="brand">${wordmark({ tag: true })}</div>
  <i class="sep"></i>
  <div class="msgs">
    <span>AI chat that knows your stream</span>
    <span>Alerts · TTS · Overlays · Games</span>
    <span>Start free at <b>domdimabot.com</b></span>
  </div>
  <i class="progress"></i>
</div>`,
  css: `
.bar{position:absolute;left:10px;right:10px;top:12px;bottom:12px;border-radius:16px;overflow:hidden;display:flex;align-items:center;
  background:linear-gradient(90deg,rgba(22,11,44,.96),rgba(14,7,30,.94));box-shadow:0 10px 26px rgba(0,0,0,.5),inset 0 0 0 1px rgba(180,138,253,.28)}
.slab{position:relative;align-self:stretch;width:150px;flex:none;display:grid;place-items:center;overflow:hidden;
  clip-path:polygon(0 0,100% 0,calc(100% - 30px) 100%,0 100%);background:linear-gradient(160deg,#7b4fd0,#5d37a8 45%,#c27ae8)}
/* The robot sits over the slab rather than inside its angled clip, so its motion never redraws through the clip. */
.mascot{position:absolute;left:0;top:0;bottom:0;width:150px;display:grid;place-items:center}
.mascot .dm-robot{width:96px;margin-right:18px;animation:bob 3s ease-in-out infinite}
.mascot .r-base{filter:drop-shadow(0 4px 6px rgba(20,0,50,.45))}
.mascot .r-eye{animation:bl 4s infinite}
${blink('bl', 4)}
.mascot .r-led{animation:led 3s ease-in-out infinite}
${keyframes('led', 3, [[0, 'opacity:0'], [50, 'opacity:1'], [100, 'opacity:0']])}
${keyframes('bob', 3, [[0, 'transform:none'], [50, 'transform:translateY(-3px)'], [100, 'transform:none']])}
/* The shine and the message slides are short eye-catchers: 30 steps a second. */
.shine{position:absolute;top:-20%;bottom:-20%;width:40px;left:-60px;transform:translateX(0) skewX(-18deg);background:linear-gradient(90deg,transparent,rgba(255,255,255,.45),transparent);animation:shine 6s ease-in-out 1s infinite}
${keyframes('shine', 6, [[0, 'transform:translateX(0) skewX(-18deg)'], [75, 'transform:translateX(0) skewX(-18deg)'], [100, 'transform:translateX(250px) skewX(-18deg)']], 'ease-in-out', FAST)}
.brand{padding:0 26px 0 14px}
.brand .dm-word{width:300px;color:#fff}
.brand .w-tag{fill:#cdb8ff}
.brand .w-spark{fill:#ffb0f6}
.brand .w-spark-box{animation:tw 2.6s ease-in-out infinite}
${twinkle('tw', 2.6)}
.sep{width:2px;height:52px;border-radius:2px;background:linear-gradient(#0000,#9e69ff,#0000);flex:none}
.msgs{position:relative;flex:1;height:44px;overflow:hidden;margin:0 20px 0 26px}
.msgs span{position:absolute;left:0;top:0;line-height:44px;font-size:21px;font-weight:600;color:#f2ecff;white-space:nowrap;opacity:0;
  animation:msg 12s cubic-bezier(.3,.7,.2,1) infinite}
.msgs span:nth-child(2){animation-delay:4s}.msgs span:nth-child(3){animation-delay:8s}
.msgs b{color:#e9a6ff}
${keyframes('msg', 12, [[0, 'transform:translateY(100%);opacity:0'], [4, 'transform:none;opacity:1'], [30, 'transform:none;opacity:1'], [34, 'transform:translateY(-100%);opacity:0'], [100, 'transform:translateY(-100%);opacity:0']], [0.3, 0.7, 0.2, 1], FAST)}
/* The thin progress line fills at a steady 15 steps a second. */
.progress{position:absolute;left:150px;right:0;bottom:0;height:3px;transform-origin:left;background:linear-gradient(90deg,#9e69ff,#ff8be5);animation:prog 4s infinite;${pace(4, 'linear')}}
@keyframes prog{from{transform:scaleX(0)}to{transform:scaleX(1)}}
`,
};
