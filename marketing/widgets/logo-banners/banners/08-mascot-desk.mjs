import { robot, wordmark, pace, paced, keyframes, blink, wink, twinkle, FAST } from '../lib/parts.mjs';

export default {
  id: 'mascot-desk',
  name: 'Mascot on Duty',
  idea: 'The robot sits at its own desk behind a nameplate and hops, blinks and winks at chat. A speech bubble rotates short lines, and little hearts float up.',
  w: 400, h: 320, minW: 240,
  html: () => `<div class="m">
  <div class="bubble"><span>Hi chat!</span><span>Beep boop, I run this chat</span><span>Get me free at domdimabot.com</span></div>
  <div class="hearts"><i></i><i></i><i></i></div>
  <div class="bot">${robot({ wink: true, led: '#ff6ec4', tips: '#fff' })}</div>
  <div class="desk"><div class="plate">${wordmark({ tag: false })}</div><div class="sub">Stream Companion</div></div>
</div>`,
  css: `
.m{position:absolute;inset:0}
.desk{position:absolute;left:12px;right:12px;bottom:12px;height:96px;border-radius:20px;display:flex;flex-direction:column;align-items:center;justify-content:center;gap:6px;
  background:linear-gradient(180deg,#3a1f73,#1d0d3c);box-shadow:0 12px 26px rgba(0,0,0,.5),inset 0 2px 0 rgba(255,255,255,.18),inset 0 0 0 1px rgba(180,138,253,.35)}
.plate .dm-word{width:290px;color:#fff}
.plate svg{filter:drop-shadow(0 2px 4px rgba(0,0,0,.4))}
.plate .w-spark{fill:#ffb0f6}
.plate .w-spark-box{animation:tw 2.4s ease-in-out infinite}
${twinkle('tw', 2.4)}
.sub{font-size:13px;font-weight:700;letter-spacing:.42em;text-transform:uppercase;color:#cdb8ff;padding-left:.42em}
/* The hop and the bubble pop are short eye-catchers: 30 steps a second. */
.bot{position:absolute;left:34px;bottom:104px;width:176px;transform-origin:50% 100%;animation:hop 6s cubic-bezier(.3,.7,.3,1) infinite}
.bot .dm-robot{width:176px}
.bot .r-base{filter:drop-shadow(0 8px 8px rgba(15,0,40,.45))}
${keyframes('hop', 6, [[0, 'transform:none'], [62, 'transform:none'], [66, 'transform:scale(1.06,.92)'], [72, 'transform:translateY(-22px) scale(.96,1.05)'], [78, 'transform:none'], [81, 'transform:scale(1.04,.95)'], [85, 'transform:none'], [100, 'transform:none']], [0.3, 0.7, 0.3, 1], FAST)}
.bot .r-eye{animation:bl 3.8s infinite}
.bot .r-wink{animation:wk 12s 5s infinite}
${blink('bl', 3.8)}${wink('wk', 12)}
.bot .r-tip{animation:tips 1.4s ease-in-out infinite alternate;${pace(1.4)}}
.bot .r-led{animation:led 2.8s steps(1) infinite}
@keyframes tips{to{opacity:1}}
@keyframes led{50%{opacity:1}}
.bubble{position:absolute;left:204px;top:22px;width:180px;height:84px;border-radius:18px;background:#fff;color:#2a1454;
  box-shadow:0 8px 18px rgba(0,0,0,.35);transform-origin:12% 100%;animation:pop 4s cubic-bezier(.3,1.6,.5,1) infinite}
.bubble::after{content:"";position:absolute;left:4px;bottom:-12px;width:26px;height:22px;background:#fff;clip-path:polygon(0 100%,30% 0,100% 0)}
.bubble span{position:absolute;inset:0;display:grid;place-items:center;padding:0 12px;text-align:center;font-size:15px;font-weight:800;line-height:1.2;opacity:0;animation:say 12s steps(1) infinite}
.bubble span:nth-child(2){animation-delay:4s}.bubble span:nth-child(3){animation-delay:8s}
@keyframes say{0%{opacity:1}33.333%,100%{opacity:0}}
${keyframes('pop', 4, [[0, 'transform:scale(.6)'], [10, 'transform:scale(1)'], [100, 'transform:scale(1)']], [0.3, 1.6, 0.5, 1], FAST)}
.hearts{position:absolute;left:196px;top:78px;width:0;height:0}
.hearts i{position:absolute;width:14px;height:14px;background:#ff7ad1;transform:rotate(45deg);opacity:0;
  animation:rise 6s ease-out infinite,fade 6s ease-out infinite;animation-timing-function:${paced(6, 'ease-out')},ease-out}
.hearts i::before,.hearts i::after{content:"";position:absolute;width:14px;height:14px;border-radius:50%;background:inherit}
.hearts i::before{left:-7px}.hearts i::after{top:-7px}
.hearts i:nth-child(2){animation-delay:2s;left:22px;background:#c79bff}
.hearts i:nth-child(3){animation-delay:4s;left:-14px;background:#ff9de4}
@keyframes rise{0%{transform:translateY(0) rotate(45deg) scale(.4)}100%{transform:translateY(-90px) rotate(45deg) scale(1)}}
${keyframes('fade', 6, [[0, 'opacity:0'], [15, 'opacity:.95'], [70, 'opacity:0'], [100, 'opacity:0']], 'ease-out')}
`,
};
