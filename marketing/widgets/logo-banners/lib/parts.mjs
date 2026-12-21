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
<clipPath id="dm-clip-leye"><rect x="0" y="0" width="342" height="602"/></clipPath>
<clipPath id="dm-clip-reye"><rect x="342" y="0" width="343" height="602"/></clipPath>
</defs></svg>`.replace(/<path /g, '<path fill-rule="evenodd" ');

/** Full-colour robot. Classes: .r-eye-l/.r-eye-r (blink/wink), .r-tips (antenna balls), .r-led (top button). */
export const robot = (cls = '') => `<svg class="dm-robot ${cls}" viewBox="0 0 685 602" aria-hidden="true">
<use href="#dm-silhouette" fill="#000"/><use class="r-housing" href="#dm-housing" fill="#5d37a8"/>
<use class="r-rim" href="#dm-rim" fill="#9e69ff"/><use href="#dm-bezel" fill="#000"/><use href="#dm-display-edge"/>
<use class="r-display" href="#dm-display" fill="#fff"/><use href="#dm-reflection"/>
<g class="r-eye r-eye-l" clip-path="url(#dm-clip-leye)"><use href="#dm-eyes" fill="#000"/></g>
<g class="r-eye r-eye-r" clip-path="url(#dm-clip-reye)"><use href="#dm-eyes" fill="#000"/></g>
<use class="r-stache" href="#dm-moustache" fill="#000"/><use class="r-led" href="#dm-button" fill="#d283f2"/>
<use class="r-ears" href="#dm-earpieces" fill="#b48afd"/><use href="#dm-earpieces-shine" fill="#fff"/>
<use class="r-tips" href="#dm-antennae" fill="#d383f2"/><use href="#dm-antennae-shine" fill="#fff"/>
</svg>`;

/** One-colour outline robot (fill = currentColor). */
export const outline = (cls = '') =>
  `<svg class="dm-outline ${cls}" viewBox="0 0 685 602" aria-hidden="true"><use href="#dm-outline" fill="currentColor"/></svg>`;

/** Inner shapes of the wordmark: .w-letters, .w-spark, and .w-tag when tag is true. */
export const wordmarkInner = ({ tag = true, fill = 'currentColor' } = {}) =>
  `<use class="w-letters" href="#dm-letters" fill="${fill}"/><use class="w-spark" href="#dm-spark" fill="${fill}"/>` +
  (tag ? `<use class="w-tag" href="#dm-tag" fill="${fill}"/>` : '');

/** Wordmark "DOMDIMABOT" (+ "Stream Companion" when tag is true). Colour = currentColor. */
export const wordmark = ({ tag = true, cls = '', extra = '', fill } = {}) =>
  `<svg class="dm-word ${cls}" viewBox="0 0 1562 ${tag ? 295 : 158}" role="img" aria-label="DomDimaBot${tag ? ' Stream Companion' : ''}">${extra}${wordmarkInner({ tag, fill })}</svg>`;

/** Spark centre inside the wordmark viewBox, for flares placed over it. */
export const SPARK = { x: 1365, y: 74.5 };

/** Base CSS every banner shares: transparent page, a fixed design stage scaled to fit the browser source. */
export const baseCss = (w, h) => `
html,body{margin:0;height:100%;background:transparent;overflow:hidden}
*{box-sizing:border-box}
.stage{position:absolute;left:50%;top:50%;width:${w}px;height:${h}px;transform:translate(-50%,-50%) scale(var(--s,1));
  font-family:"Segoe UI",system-ui,-apple-system,Roboto,"Helvetica Neue",Arial,sans-serif;-webkit-font-smoothing:antialiased}
svg{display:block;overflow:visible}
.dm-robot .r-eye,.dm-word .w-spark{transform-box:fill-box;transform-origin:center}
@keyframes dm-blink{0%,93%,100%{transform:scaleY(1)}96%{transform:scaleY(.08)}}
@keyframes dm-wink{0%,70%,82%,100%{transform:scaleY(1)}73%,79%{transform:scaleY(.08)}}
@keyframes dm-twinkle{0%,100%{transform:scale(1) rotate(0)}45%{transform:scale(1.25) rotate(45deg)}55%{transform:scale(.9) rotate(45deg)}}
`;

/** Scale-to-fit plus a pause switch the gallery uses (postMessage {dmMotion:false|true}). */
export const baseJs = (w, h) => `
(()=>{const st=document.querySelector('.stage');const fit=()=>st.style.setProperty('--s',Math.min(innerWidth/${w},innerHeight/${h}));
addEventListener('resize',fit);fit();
addEventListener('message',(e)=>{if(!e.data||typeof e.data.dmMotion!=='boolean')return;const run=e.data.dmMotion;
document.getAnimations().forEach((a)=>run?a.play():a.pause());document.querySelectorAll('svg').forEach((s)=>run?s.unpauseAnimations():s.pauseAnimations());});})();
`;
