// Brand parts for the logo banners, read from the approved SVGs so the banners always match the logo files.
// The robot keeps its named parts (eyes, antenna tips, LED button) so banners can blink, wink and light them.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../../..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');

const MARK = read('dimasite/public/assets/brand/mark.svg'); // robot, viewBox 0 0 685 602
const WORD = read('dimasite/public/assets/brand/wordmark-on-dark.svg'); // wordmark, viewBox 0 0 1562 295
const OUTLINE = read('marketing/brand/robot-white.svg'); // one-colour outline robot, viewBox 0 0 685 602

const pathD = (svg, id) => {
  const m = svg.match(new RegExp(`<path id="${id}"[^>]* d="([^"]+)"`));
  if (!m) throw new Error(`missing path #${id}`);
  return m[1];
};
const groupInner = (svg, id) => {
  const start = svg.indexOf(`<g id="${id}"`);
  if (start < 0) throw new Error(`missing group #${id}`);
  // The groups we copy are shallow enough to find their end by counting <g> tags.
  let depth = 0;
  const re = /<g\b[^>]*>|<\/g>/g;
  re.lastIndex = start;
  let m;
  while ((m = re.exec(svg))) {
    depth += m[0] === '</g>' ? -1 : 1;
    if (depth === 0) return svg.slice(start, m.index + 4);
  }
  throw new Error(`unclosed group #${id}`);
};
const stripFill = (s) => s.replace(/ fill="#[0-9a-f]{3,6}"/gi, '');

const robotIds = ['silhouette', 'housing', 'rim', 'bezel', 'display', 'eyes', 'moustache', 'button', 'earpieces',
  'earpieces-shine', 'antennae', 'antennae-shine'];

// Wordmark: everything inside #wordmark except the spark and the tagline, which banners animate on their own.
const wordGroup = groupInner(WORD, 'wordmark');
const letters = stripFill(wordGroup
  .replace(/<path id="spark"[^>]*\/>/, '')
  .replace(/<path id="stream-companion"[^>]*\/>/, '')
  .replace(/^<g id="wordmark"[^>]*>/, '')
  .replace(/<\/g>$/, '')
  .replace(/ id="[^"]+"/g, ''));

/** Hidden SVG with every shape, referenced by <use>. Put it once per document. */
// The source files set fill-rule=evenodd on their root; <use> copies don't inherit it from there, so every path gets it.
export const defs = `<svg width="0" height="0" style="position:absolute" aria-hidden="true" focusable="false"><defs>
${robotIds.map((id) => `<path id="dm-${id}" d="${pathD(MARK, id)}"/>`).join('\n')}
<radialGradient id="dm-glow"><stop stop-color="#f2fbff"/><stop offset="1" stop-color="#f2fbff" stop-opacity="0"/></radialGradient>
${groupInner(MARK, 'display-edge').replace('id="display-edge"', 'id="dm-display-edge"')}
${groupInner(MARK, 'reflection').replace('id="reflection"', 'id="dm-reflection"').replace(/<defs>.*?<\/defs>/s, '').replace('url(#glow)', 'url(#dm-glow)')}
<path id="dm-outline" d="${pathD(OUTLINE, 'silhouette')}"/>
<g id="dm-letters" transform="translate(-769 -285)">${letters}</g>
<path id="dm-spark" transform="translate(-769 -285)" d="${pathD(WORD, 'spark')}"/>
<path id="dm-tag" transform="translate(-769 -285)" d="${pathD(WORD, 'stream-companion')}"/>
</defs></svg>`.replace(/<path /g, '<path fill-rule="evenodd" ');


// Banners run for hours as OBS browser sources on gaming PCs, so the moving parts are built to stay cheap:
// - Only transform and opacity animate, so the compositor runs them without main-thread work or repaints.
// - Animated elements are plain boxes; filters, blend modes and other costly paint sit on static children inside them,
//   so they are drawn once into the animated layer and only moved afterwards.
// - The parts of the logo that move (eyes, LED, antenna tips, wordmark spark) are small layers of their own, so the
//   big logo, and the glow around it, is never redrawn when they move.
const pc = (v) => `${+(v * 100).toFixed(4)}%`;
const box = ([x, y, w, h]) => `left:${pc(x / 685)};top:${pc(y / 602)};width:${pc(w / 685)};height:${pc(h / 602)}`;
// Windows on the robot (viewBox 0 0 685 602), each centred on its part so scaling it keeps the part in place.
const EYE_L = [190, 318, 82, 85], EYE_R = [413, 318, 82, 85], LED = [318, 104, 48, 22];
const TIP_L = [124, 12, 58, 58], TIP_R = [504, 12, 58, 58];
const part = (cls, win, inner) => `<svg class="${cls}" viewBox="${win.join(' ')}" aria-hidden="true">${inner}</svg>`;

/** Full-colour robot: a static base plus small layers for the parts that move.
 *  .r-eye (both eyes) blinks; with wink, the right eye sits in .r-wink so a wink composes with the blink.
 *  led / tips: the colour the LED button / antenna tips light up to; .r-led / .r-tip fade in from opacity 0.
 *  extra: markup drawn behind the robot. Size it with width or height; the aspect ratio is fixed. */
export const robot = ({ cls = '', wink = false, led = '', tips = '', extra = '' } = {}) => {
  const eye = '<use href="#dm-eyes" fill="#000"/>';
  const tip = `<use href="#dm-antennae" fill="${tips}"/><use href="#dm-antennae-shine" fill="#fff"/>`;
  return `<div class="dm-robot ${cls}">${extra}<svg class="r-base" viewBox="0 0 685 602" aria-hidden="true">
<use href="#dm-silhouette" fill="#000"/><use href="#dm-housing" fill="#5d37a8"/><use href="#dm-rim" fill="#9e69ff"/>
<use href="#dm-bezel" fill="#000"/><use href="#dm-display-edge"/><use href="#dm-display" fill="#fff"/><use href="#dm-reflection"/>
<use href="#dm-moustache" fill="#000"/><use href="#dm-button" fill="#d283f2"/><use href="#dm-earpieces" fill="#b48afd"/>
<use href="#dm-earpieces-shine" fill="#fff"/><use href="#dm-antennae" fill="#d383f2"/><use href="#dm-antennae-shine" fill="#fff"/>
</svg>${part('r-part r-eye r-eye-l', EYE_L, eye)}` +
    (wink ? `<span class="r-part r-wink">${part('r-eye', EYE_R, eye)}</span>` : part('r-part r-eye r-eye-r', EYE_R, eye)) +
    (led ? part('r-part r-led', LED, `<use href="#dm-button" fill="${led}"/>`) : '') +
    (tips ? part('r-part r-tip r-tip-l', TIP_L, tip) + part('r-part r-tip r-tip-r', TIP_R, tip) : '') + '</div>';
};

/** One-colour outline robot (fill = currentColor). */
export const outline = (cls = '') =>
  `<svg class="dm-outline ${cls}" viewBox="0 0 685 602" aria-hidden="true"><use href="#dm-outline" fill="currentColor"/></svg>`;

/** Wordmark "DOMDIMABOT" (+ "Stream Companion" when tag is true), colour = currentColor. Size it with width.
 *  .w-main holds the letters (.w-letters, .w-tag); the spark (.w-spark) sits in its own .w-spark-box to twinkle. */
export const wordmark = ({ tag = true, cls = '' } = {}) =>
  `<div class="dm-word${tag ? ' has-tag' : ''} ${cls}" role="img" aria-label="DomDimaBot${tag ? ' Stream Companion' : ''}">` +
  `<div class="w-main"><svg viewBox="0 0 1562 ${tag ? 295 : 158}" aria-hidden="true">` +
  `<use class="w-letters" href="#dm-letters" fill="currentColor"/>${tag ? '<use class="w-tag" href="#dm-tag" fill="currentColor"/>' : ''}</svg></div>` +
  `<span class="w-spark-box"><svg viewBox="1324.5 28.55 80 92" aria-hidden="true"><use class="w-spark" href="#dm-spark" fill="currentColor"/></svg></span></div>`;

// Pacing. While any animation runs, Chromium wakes on every display frame, but it only redraws when something
// changed, and each redraw costs far more than a wake-up. So motion changes on a shared frame grid: slow ambient
// motion holds each value for 1/15 s, short eye-catching moments (sweeps, hops, slides, pulses) for 1/30 s.
// 15 and 30 FPS divide both common OBS rates (30 and 60 FPS), so the steps stay evenly spaced on stream, and on a
// 60 Hz display Chromium redraws at most every second frame. Durations and delays are whole frames of the grid, so
// every paced animation changes on the same frames.
const SLOW = 15;
export const FAST = 30;
const FPS = SLOW;
const EASE = { ease: [0.25, 0.1, 0.25, 1], 'ease-in': [0.42, 0, 1, 1], 'ease-out': [0, 0, 0.58, 1], 'ease-in-out': [0.42, 0, 0.58, 1] };
const bezier = (x1, y1, x2, y2) => (x) => {
  const at = (a, b, u) => 3 * a * u * (1 - u) ** 2 + 3 * b * u * u * (1 - u) + u ** 3;
  let lo = 0, hi = 1, u = x;
  for (let i = 0; i < 40 && Math.abs(at(x1, x2, u) - x) > 1e-7; i++) {
    if (at(x1, x2, u) < x) lo = u; else hi = u;
    u = (lo + hi) / 2;
  }
  return at(y1, y2, u);
};
const num = (v) => String(+v.toFixed(3));

/** Timing function for one keyframe interval of `seg` seconds: the easing (a keyword or cubic-bezier numbers)
 *  sampled every 1/fps s and held, as a stepped linear() curve. Browsers without linear() ignore the declaration and
 *  keep the smooth easing of the animation shorthand before it. */
export const paced = (seg, ease = 'ease-in-out', fps = FPS) => {
  const n = Math.max(1, Math.round(seg * fps));
  if (ease === 'linear') return `steps(${n})`;
  const y = bezier(...(EASE[ease] || ease));
  const pts = [];
  for (let k = 0; k < n; k++) pts.push(`${num(y(k / n))} ${num((100 * k) / n)}% ${num((100 * (k + 1)) / n)}%`);
  return `linear(${pts.join(',')},1)`;
};
/** The declaration form of paced(), for animations whose keyframe intervals all last `seg` seconds. */
export const pace = (seg, ease, fps) => `animation-timing-function:${paced(seg, ease, fps)}`;

/** @keyframes for an animation `dur` seconds long. stops: [[percent, declarations], ...]. Each stop moves to the
 *  nearest frame of the grid (0% and 100% stay put) and each interval that changes is paced with `ease`. */
export const keyframes = (name, dur, stops, ease = 'ease-in-out', fps = FPS) => {
  const frame = 100 / (dur * fps);
  const at = stops.map(([p, d]) => [p === 0 || p === 100 ? p : Math.round(p / frame) * frame, d]);
  const body = at.map(([p, d], i) => {
    const next = at[i + 1];
    const tf = next && next[1] !== d ? `;${pace(((next[0] - p) / 100) * dur, ease, fps)}` : '';
    return `${num(p)}%{${d}${tf}}`;
  }).join('');
  return `@keyframes ${name}{${body}}`;
};

const OPEN = 'transform:scaleY(1)', SHUT = 'transform:scaleY(.08)';
/** Eye blink (easing ease), right-eye wink (ease) and spark twinkle (ease-in-out) for one duration each. */
export const blink = (name, dur, fps) => keyframes(name, dur, [[0, OPEN], [93, OPEN], [96, SHUT], [100, OPEN]], 'ease', fps);
export const wink = (name, dur, fps) => keyframes(name, dur, [[0, OPEN], [70, OPEN], [73, SHUT], [79, SHUT], [82, OPEN], [100, OPEN]], 'ease', fps);
export const twinkle = (name, dur, fps) => keyframes(name, dur, [[0, 'transform:scale(1) rotate(0deg)'],
  [45, 'transform:scale(1.25) rotate(45deg)'], [55, 'transform:scale(.9) rotate(45deg)'], [100, 'transform:scale(1) rotate(0deg)']], 'ease-in-out', fps);

/** Base CSS every banner shares: transparent page, a fixed design stage scaled to fit the browser source. */
export const baseCss = (w, h) => `
html,body{margin:0;height:100%;background:transparent;overflow:hidden}
*{box-sizing:border-box}
.stage{position:absolute;left:50%;top:50%;width:${w}px;height:${h}px;transform:translate(-50%,-50%) scale(var(--s,1));
  font-family:"Segoe UI",system-ui,-apple-system,Roboto,"Helvetica Neue",Arial,sans-serif;-webkit-font-smoothing:antialiased}
svg{display:block;overflow:visible}
.dm-robot{position:relative;aspect-ratio:685/602}
/* Positioned so it paints above the extra layers behind it (they are absolutely positioned). */
.r-base{position:relative;width:100%;height:100%}
.r-part{position:absolute;overflow:hidden;pointer-events:none}
.r-eye-l{${box(EYE_L)}}.r-eye-r,.r-wink{${box(EYE_R)}}.r-wink{overflow:visible}
.r-wink>svg{width:100%;height:100%;overflow:hidden}
.r-led{${box(LED)};opacity:0}.r-tip-l{${box(TIP_L)};opacity:0}.r-tip-r{${box(TIP_R)};opacity:0}
.dm-word{position:relative}
.w-main svg{width:100%;height:auto}
.w-spark-box{position:absolute;left:${pc(1324.5 / 1562)};width:${pc(80 / 1562)};top:${pc(28.55 / 158)};height:${pc(92 / 158)};pointer-events:none}
.has-tag .w-spark-box{top:${pc(28.55 / 295)};height:${pc(92 / 295)}}
.w-spark-box svg{position:relative;width:100%;height:100%}
`;

/** Scale-to-fit plus a pause switch the gallery uses (postMessage {dmMotion:false|true}). */
export const baseJs = (w, h) => `
(()=>{const st=document.querySelector('.stage');const fit=()=>st.style.setProperty('--s',Math.min(innerWidth/${w},innerHeight/${h}));
addEventListener('resize',fit);fit();
addEventListener('message',(e)=>{if(!e.data||typeof e.data.dmMotion!=='boolean')return;const run=e.data.dmMotion;
document.getAnimations().forEach((a)=>run?a.play():a.pause());document.querySelectorAll('svg').forEach((s)=>run?s.unpauseAnimations():s.pauseAnimations());});})();
`;
