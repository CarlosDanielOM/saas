// Shared benchmark for the logo banners, so every candidate is measured the same way.
//
//   node marketing/widgets/logo-banners/bench.mjs cpu    <distDir> [--seconds 15] [--rounds 2] [--only 01,05] [--json out.json]
//   node marketing/widgets/logo-banners/bench.mjs frames <distDir> <outDir> [--only 01,05]
//   node marketing/widgets/logo-banners/bench.mjs diff   <framesA> <framesB>
//
// cpu:    opens one banner at a time at its design size in headless Chromium and reports CPU ms per second of wall time,
//         summed over every Chromium process (browser, renderer, GPU, utility), plus the renderer's main-thread task,
//         style and layout time. An empty transparent page is measured first as the floor. Headless Chromium composites
//         and rasterizes in software, so absolute numbers run higher than OBS on a real GPU; compare candidates only
//         with each other, on the same host, in the same run conditions.
// frames: freezes every CSS animation and SVG animation at fixed times (0.0 s to 12.0 s) and saves one PNG per time,
//         so two builds can be compared picture for picture. JavaScript timers are not frozen (the banners use none).
// diff:   compares two frames folders file by file and prints the share of pixels that differ by more than 24/255
//         in any channel.
//
// Host rule: run one at a time, capped:  systemd-run --user --scope --quiet -p MemoryMax=2G -p CPUQuota=200% nice -n 10 node …
import fs from 'node:fs';
import path from 'node:path';
import { chromium } from 'playwright';

const [mode, a, b] = process.argv.slice(2);
const opt = (name, def) => { const i = process.argv.indexOf('--' + name); return i > 0 ? process.argv[i + 1] : def; };
const only = opt('only', '').split(',').filter(Boolean);
const banners = (dir) => fs.readdirSync(dir).filter((f) => /^\d\d-.*\.html$/.test(f)).sort()
  .filter((f) => !only.length || only.includes(f.slice(0, 2)));
const sizeOf = (html) => { const m = html.match(/\.stage\{[^}]*?width:(\d+)px;height:(\d+)px/); if (!m) throw new Error('no stage size'); return [+m[1], +m[2]]; };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const TIMES = [0, 0.5, 1, 1.5, 2, 3, 4, 4.5, 5, 5.5, 6, 7, 8, 9, 10, 11, 12];

async function cpu(dir) {
  const seconds = +opt('seconds', 15), rounds = +opt('rounds', 2);
  const browser = await chromium.launch();
  const sys = await browser.newBrowserCDPSession();
  const total = async () => (await sys.send('SystemInfo.getProcessInfo')).processInfo.reduce((s, p) => s + p.cpuTime, 0);
  const measure = async (url, w, h) => {
    const page = await browser.newPage({ viewport: { width: w, height: h } });
    const cdp = await page.context().newCDPSession(page);
    await cdp.send('Performance.enable');
    await page.goto(url);
    await sleep(3000); // warm-up: entry animations, first raster
    const metrics = async () => Object.fromEntries((await cdp.send('Performance.getMetrics')).metrics.map((m) => [m.name, m.value]));
    const m0 = await metrics(), c0 = await total(), t0 = performance.now();
    await sleep(seconds * 1000);
    const m1 = await metrics(), c1 = await total(), wall = (performance.now() - t0) / 1000;
    await page.close();
    const per = (k) => ((m1[k] - m0[k]) * 1000) / wall;
    return { cpu: ((c1 - c0) * 1000) / wall, task: per('TaskDuration'), style: per('RecalcStyleDuration'), layout: per('LayoutDuration') };
  };
  const empty = 'data:text/html,<style>html,body{margin:0;background:transparent}</style>';
  const rows = [];
  for (let r = 0; r < rounds; r++) {
    rows.push({ name: '00-empty', ...(await measure(empty, 720, 200)) });
    for (const f of banners(dir)) {
      const [w, h] = sizeOf(fs.readFileSync(path.join(dir, f), 'utf8'));
      rows.push({ name: f.replace(/\.html$/, ''), w, h, ...(await measure('file://' + path.resolve(dir, f), w, h)) });
    }
  }
  await browser.close();
  const byName = new Map();
  for (const r of rows) (byName.get(r.name) || byName.set(r.name, []).get(r.name)).push(r);
  const out = [...byName].map(([name, rs]) => {
    const avg = (k) => rs.reduce((s, r) => s + r[k], 0) / rs.length;
    return { name, size: rs[0].w ? `${rs[0].w}x${rs[0].h}` : '', cpu: avg('cpu'), cpuMin: Math.min(...rs.map((r) => r.cpu)), cpuMax: Math.max(...rs.map((r) => r.cpu)), task: avg('task'), style: avg('style'), layout: avg('layout') };
  });
  console.log(`CPU ms per second (all Chromium processes), ${seconds} s x ${rounds} rounds, avg [min-max]; main-thread task / style / layout ms/s`);
  for (const o of out) console.log(`${o.name.padEnd(20)} ${o.size.padEnd(8)} cpu ${o.cpu.toFixed(0).padStart(4)} [${o.cpuMin.toFixed(0)}-${o.cpuMax.toFixed(0)}]  task ${o.task.toFixed(1).padStart(6)}  style ${o.style.toFixed(1).padStart(5)}  layout ${o.layout.toFixed(1).padStart(5)}`);
  const json = opt('json'); if (json) fs.writeFileSync(json, JSON.stringify({ seconds, rounds, at: new Date().toISOString(), results: out }, null, 2));
}

async function frames(dir, outDir) {
  const browser = await chromium.launch();
  for (const f of banners(dir)) {
    const [w, h] = sizeOf(fs.readFileSync(path.join(dir, f), 'utf8'));
    const page = await browser.newPage({ viewport: { width: w, height: h } });
    await page.goto('file://' + path.resolve(dir, f));
    await page.addStyleTag({ content: 'html{background:#3b6f8f}' });
    await page.evaluate(() => { document.getAnimations().forEach((x) => x.pause()); document.querySelectorAll('svg').forEach((s) => s.pauseAnimations()); });
    const dest = path.join(outDir, f.replace(/\.html$/, ''));
    fs.mkdirSync(dest, { recursive: true });
    for (const t of TIMES) {
      await page.evaluate((ms) => {
        // Animation time = timeline time minus start time; set it so each animation sits where it would be at `ms`.
        document.getAnimations().forEach((x) => { x.currentTime = ms; });
        document.querySelectorAll('svg').forEach((s) => s.setCurrentTime(ms / 1000));
      }, t * 1000);
      await page.waitForTimeout(50);
      await page.screenshot({ path: path.join(dest, `t${t.toFixed(1).padStart(4, '0')}.png`) });
    }
    await page.close();
  }
  await browser.close();
  console.log('frames written to ' + outDir);
}

async function diff(dirA, dirB) {
  const browser = await chromium.launch();
  const page = await browser.newPage();
  let worst = 0;
  for (const name of fs.readdirSync(dirA).sort()) {
    const fa = path.join(dirA, name), fb = path.join(dirB, name);
    if (!fs.existsSync(fb)) { console.log(`${name}: missing in B`); continue; }
    const shares = [];
    for (const png of fs.readdirSync(fa).filter((x) => x.endsWith('.png')).sort()) {
      const pb = path.join(fb, png);
      if (!fs.existsSync(pb)) { shares.push([png, NaN]); continue; }
      const share = await page.evaluate(async ([x, y]) => {
        const load = async (src) => { const img = new Image(); img.src = src; await img.decode(); return img; };
        const [i1, i2] = await Promise.all([load(x), load(y)]);
        if (i1.width !== i2.width || i1.height !== i2.height) return 1;
        const px = (img) => { const c = new OffscreenCanvas(img.width, img.height); const g = c.getContext('2d'); g.drawImage(img, 0, 0); return g.getImageData(0, 0, img.width, img.height).data; };
        const d1 = px(i1), d2 = px(i2); let bad = 0;
        for (let i = 0; i < d1.length; i += 4) if (Math.abs(d1[i] - d2[i]) > 24 || Math.abs(d1[i + 1] - d2[i + 1]) > 24 || Math.abs(d1[i + 2] - d2[i + 2]) > 24) bad++;
        return bad / (d1.length / 4);
      }, ['data:image/png;base64,' + fs.readFileSync(path.join(fa, png)).toString('base64'), 'data:image/png;base64,' + fs.readFileSync(pb).toString('base64')]);
      shares.push([png, share]);
    }
    const max = Math.max(...shares.map((s) => s[1]));
    worst = Math.max(worst, max);
    console.log(`${name.padEnd(20)} max ${(max * 100).toFixed(2)}%  ` + shares.filter((s) => s[1] > 0.005).map(([p, s]) => `${p} ${(s * 100).toFixed(1)}%`).join(', '));
  }
  await browser.close();
  console.log(`worst frame: ${(worst * 100).toFixed(2)}% of pixels differ`);
}

if (mode === 'cpu' && a) await cpu(a);
else if (mode === 'frames' && a && b) await frames(a, b);
else if (mode === 'diff' && a && b) await diff(a, b);
else { console.error('usage: bench.mjs cpu <distDir> | frames <distDir> <outDir> | diff <framesA> <framesB>'); process.exit(2); }
