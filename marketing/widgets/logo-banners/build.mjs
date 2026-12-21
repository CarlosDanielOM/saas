// Builds the logo banner proposals: one standalone page per banner (an OBS browser source that scales to its box)
// and a gallery that shows all of them over stream-like backgrounds.
//   node marketing/widgets/logo-banners/build.mjs [outDir]   (default: marketing/widgets/logo-banners/dist)
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { defs, baseCss, baseJs } from './lib/parts.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const out = path.resolve(process.argv[2] || path.join(here, 'dist'));
fs.mkdirSync(out, { recursive: true });

const files = fs.readdirSync(path.join(here, 'banners')).filter((f) => f.endsWith('.mjs')).sort();
const banners = [];
for (const f of files) {
  const b = (await import(pathToFileURL(path.join(here, 'banners', f)))).default;
  b.num = Number(f.slice(0, 2));
  banners.push(b);
}

const headFor = (b) => `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>DomDimaBot banner ${String(b.num).padStart(2, '0')} · ${b.name}</title>
<style>${baseCss(b.w, b.h)}${b.css}</style></head>
<body>`;
const bodyFor = (b) => `<div class="stage">${b.html()}</div><script>${baseJs(b.w, b.h)}</script></body></html>`;
const pageFor = (b) => headFor(b) + defs + bodyFor(b);

for (const b of banners) {
  b.page = pageFor(b);
  fs.writeFileSync(path.join(out, `${String(b.num).padStart(2, '0')}-${b.id}.html`), b.page);
}

const cards = banners.map((b) => `
<article class="card" id="b${b.num}" data-w="${b.w}" data-h="${b.h}" data-min="${b.minW}">
  <header>
    <span class="num">${b.num}</span>
    <div class="meta">
      <h2>${b.name}</h2>
      <p>${b.idea}</p>
      <p class="sizes">Design ${b.w}×${b.h} · Minimum ${b.minW}×${Math.round((b.minW * b.h) / b.w)} on a 1080p canvas</p>
    </div>
    <button type="button" class="pick" aria-pressed="false" data-num="${b.num}">Pick</button>
  </header>
  <div class="preview"><iframe title="Banner ${b.num}: ${b.name}"></iframe></div>
</article>`).join('');

const gallery = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Logo banner proposals</title>
<style>
:root{color-scheme:dark;--bg:#0e0a18;--panel:#17112a;--line:#2d2347;--text:#f2ecff;--muted:#b8acd6;--accent:#b48afd;--accent-2:#d283f2}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--text);font:15px/1.5 "Segoe UI",system-ui,-apple-system,Roboto,Arial,sans-serif;padding-bottom:84px}
.wrap{max-width:1100px;margin:0 auto;padding:20px 16px}
h1{font-size:24px;margin:0 0 4px}
.lead{margin:0 0 16px;color:var(--muted);max-width:70ch}
.controls{display:flex;flex-wrap:wrap;gap:12px 20px;margin-bottom:18px}
fieldset{border:0;margin:0;padding:0;display:flex;align-items:center;gap:8px;flex-wrap:wrap}
legend{float:left;margin-right:4px;font-size:13px;color:var(--muted)}
.seg{display:inline-flex;border:1px solid var(--line);border-radius:10px;overflow:hidden}
.seg label{position:relative}
.seg input{position:absolute;opacity:0;inset:0}
.seg span{display:block;padding:7px 12px;font-size:14px;cursor:pointer;min-height:36px}
.seg input:checked+span{background:var(--accent);color:#1a0d33;font-weight:700}
.seg input:focus-visible+span{outline:2px solid #fff;outline-offset:-3px}
.list{display:grid;gap:18px}
.card{background:var(--panel);border:1px solid var(--line);border-radius:16px;overflow:hidden}
.card header{display:flex;gap:12px;align-items:flex-start;padding:14px}
.num{flex:none;width:38px;height:38px;border-radius:10px;display:grid;place-items:center;font-weight:800;font-size:18px;background:linear-gradient(160deg,#5d37a8,#d283f2)}
.meta{flex:1;min-width:0}
h2{margin:0;font-size:18px}
.meta p{margin:2px 0 0;color:var(--muted);font-size:14px}
.meta .sizes{font-size:12.5px;color:#9a8dbd}
.pick{flex:none;min-height:40px;min-width:76px;padding:0 14px;border-radius:10px;border:1px solid var(--accent);background:transparent;color:var(--text);font:inherit;font-weight:700;cursor:pointer}
.pick[aria-pressed="true"]{background:var(--accent);color:#1a0d33}
.pick[aria-pressed="true"]::before{content:"✓ "}
.pick:focus-visible{outline:2px solid #fff;outline-offset:2px}
.preview{position:relative;display:grid;place-items:center;min-height:200px;padding:24px 12px;overflow:hidden}
.preview iframe{display:block;border:0;background:transparent;color-scheme:normal}
body[data-bg="game"] .preview{background:
  radial-gradient(60px 60px at 82% 22%,#fff6c9,#ffd56b 40%,transparent 70%),
  linear-gradient(170deg,transparent 58%,#2e6b3a 58.5%,#24552e 70%,#1b3f22),
  linear-gradient(195deg,transparent 48%,#4a7f5a 48.5%,#3a6648 66%,transparent 66.5%),
  linear-gradient(180deg,#5aa6e0,#9ad1f0 55%,#cfe9f5)}
body[data-bg="dark"] .preview{background:#0b0b10}
body[data-bg="light"] .preview{background:#f3f4f6}
body[data-bg="busy"] .preview{background:repeating-conic-gradient(from 10deg at 30% 60%,#ff4d6d 0 12deg,#ffd166 0 24deg,#06d6a0 0 36deg,#118ab2 0 48deg,#ef476f 0 60deg)}
.bar{position:fixed;left:0;right:0;bottom:0;background:rgba(14,10,24,.96);border-top:1px solid var(--line);padding:12px 16px}
.bar .in{max-width:1100px;margin:0 auto;display:flex;align-items:center;gap:12px;flex-wrap:wrap}
.bar output{flex:1;min-width:180px}
.bar button{min-height:40px;padding:0 16px;border-radius:10px;border:0;background:var(--accent-2);color:#1a0d33;font:inherit;font-weight:800;cursor:pointer}
.bar button:disabled{opacity:.5;cursor:default}
.bar button:focus-visible{outline:2px solid #fff;outline-offset:2px}
@media (min-width:760px){.wrap{padding:28px 24px}h1{font-size:28px}.preview{min-height:260px}}
</style></head>
<body data-bg="game">
<main class="wrap">
  <h1>Logo banner proposals</h1>
  <p class="lead">The shortlist: eight animated DomDimaBot banners for the "show our logo, get 10% off credits" offer. Each one is a transparent page that scales to any Overlay Studio box. The logo never fades out or leaves its spot, so it stays visible the whole time. Numbers match the first round of ten (7 and 9 were dropped).</p>
  <div class="controls">
    <fieldset><legend>Background</legend><div class="seg">
      <label><input type="radio" name="bg" value="game" checked><span>Game</span></label>
      <label><input type="radio" name="bg" value="dark"><span>Dark</span></label>
      <label><input type="radio" name="bg" value="light"><span>Light</span></label>
      <label><input type="radio" name="bg" value="busy"><span>Busy</span></label>
    </div></fieldset>
    <fieldset><legend>Size</legend><div class="seg">
      <label><input type="radio" name="size" value="design" checked><span>Design</span></label>
      <label><input type="radio" name="size" value="min"><span>Minimum</span></label>
    </div></fieldset>
    <fieldset><legend>Motion</legend><div class="seg">
      <label><input type="radio" name="motion" value="on" checked><span>Play</span></label>
      <label><input type="radio" name="motion" value="off"><span>Pause</span></label>
    </div></fieldset>
  </div>
  <div class="list">${cards}</div>
</main>
<div class="bar"><div class="in"><output id="picks" aria-live="polite">No picks yet</output><button type="button" id="copy" disabled>Copy picks</button></div></div>
<script>
const DM_DEFS=${JSON.stringify(defs).replace(/</g, '\\u003c')};
const DM_PAGES=${JSON.stringify(banners.map((b) => [headFor(b), bodyFor(b)])).replace(/</g, '\\u003c')};
</script>
<script>
(()=>{
document.querySelectorAll('.card iframe').forEach((f,i)=>{f.srcdoc=DM_PAGES[i][0]+DM_DEFS+DM_PAGES[i][1];});
const cards=[...document.querySelectorAll('.card')];
let mode='design';
const size=()=>{for(const c of cards){const w=+c.dataset.w,h=+c.dataset.h,min=+c.dataset.min;
  const avail=c.querySelector('.preview').clientWidth-24;let tw=mode==='min'?min:w;tw=Math.min(tw,avail);
  const f=c.querySelector('iframe');f.style.width=tw+'px';f.style.height=Math.round(tw*h/w)+'px';}};
new ResizeObserver(size).observe(document.querySelector('.list'));size();
document.addEventListener('change',(e)=>{const t=e.target;if(t.name==='bg')document.body.dataset.bg=t.value;
  if(t.name==='size'){mode=t.value;size();}
  if(t.name==='motion')for(const f of document.querySelectorAll('iframe'))f.contentWindow&&f.contentWindow.postMessage({dmMotion:t.value==='on'},'*');});
const picks=new Set();const out=document.getElementById('picks');const copy=document.getElementById('copy');
const text=()=>picks.size?'I pick banners '+[...picks].sort((a,b)=>a-b).join(', '):'';
document.addEventListener('click',(e)=>{const b=e.target.closest('.pick');if(!b)return;const n=+b.dataset.num;
  picks.has(n)?picks.delete(n):picks.add(n);b.setAttribute('aria-pressed',picks.has(n));
  out.textContent=picks.size?text()+'':'No picks yet';copy.disabled=!picks.size;});
copy.addEventListener('click',async()=>{try{await navigator.clipboard.writeText(text());copy.textContent='Copied';}catch{copy.textContent='Copy failed';}setTimeout(()=>copy.textContent='Copy picks',1500);});
})();
</script>
</body></html>`;
fs.writeFileSync(path.join(out, 'gallery.html'), gallery);
console.log(`built ${banners.length} banners + gallery.html in ${out}`);
