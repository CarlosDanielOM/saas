#!/usr/bin/env node
// File import/export + OBS export check for the standalone StreamForge editor.
// Usage: node streamforge-deepseek/files-check.mjs <editor.html>
// First saves the untouched default OBS download to tmp/streamforge-qa/default.obs.html.
// Runs one headless Chromium at 1440x900 with remote requests blocked; never mutates the app.

import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { chromium } from '../ops/checks/lib/browser-kit.mjs';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(__dirname, '..');
const outDir = path.join(repoRoot, 'tmp', 'streamforge-qa');
const defaultObsPath = path.join(outDir, 'default.obs.html');
const fixtureObsPath = path.join(outDir, '.files-check-fixture.obs.html');

const htmlArg = process.argv[2];
if (!htmlArg || htmlArg === '-h' || htmlArg === '--help') {
  console.error('Usage: node streamforge-deepseek/files-check.mjs <editor.html>');
  process.exit(htmlArg ? 0 : 2);
}
const htmlPath = path.resolve(process.cwd(), htmlArg);
if (!fs.existsSync(htmlPath) || !fs.statSync(htmlPath).isFile()) {
  console.error(`Not a local HTML file: ${htmlPath}`);
  process.exit(2);
}

const editorDir = fs.realpathSync(path.dirname(htmlPath));
const mainUrl = pathToFileURL(htmlPath).href;
const mainNoHash = mainUrl.split('#')[0];
const firstLine = (error) => String(error?.message || error).split('\n')[0];
const schemeOf = (url) => (/^([a-z][a-z0-9+.-]*):/i.exec(url) || [])[1]?.toLowerCase() || '';
const stripHash = (url) => url.split('#')[0];
const isInside = (root, target) => {
  const rel = path.relative(root, target);
  return rel === '' || (!path.isAbsolute(rel) && rel !== '..' && !rel.startsWith(`..${path.sep}`));
};

// Safe local fixtures: a 1x1 PNG and a small system TTF/OTF (under the 1 MB font limit).
const IMAGE_PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
);
const FONT_CANDIDATES = [
  '/usr/share/fonts/truetype/liberation/LiberationSans-Regular.ttf',
  '/usr/share/fonts/truetype/liberation2/LiberationSans-Regular.ttf',
  '/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf',
  '/usr/share/fonts/truetype/noto/NotoSans-Regular.ttf',
  '/usr/share/fonts/truetype/freefont/FreeSans.ttf',
];
const fontPath = FONT_CANDIDATES.find((candidate) => {
  try {
    const stat = fs.statSync(candidate);
    return stat.isFile() && stat.size > 0 && stat.size <= 1024 * 1024;
  } catch {
    return false;
  }
});
if (!fontPath) {
  console.error('No local system TTF/OTF under 1 MB found for the font upload fixture');
  process.exit(2);
}
const fontBuffer = fs.readFileSync(fontPath);
const fontExt = path.extname(fontPath).toLowerCase();
const fontName = `qa-sample-font${fontExt}`;
const fontMime = fontExt === '.otf' ? 'font/otf' : 'font/ttf';
const PAYLOAD = 'QA </script><script>window.__SF_XSS__=1</script> <img src=x onerror="window.__SF_XSS__=2"> & </SCRIPT>';

const passed = [];
let currentStep = '';
async function step(name, fn) {
  currentStep = name;
  await fn();
  passed.push(name);
  console.log(`[PASS] ${name}`);
}

let browser;
let context;
let editorPage;
let failed = null;
const blocked = [];
const editorErrors = [];
const editorConsoleErrors = [];
let obsNoHash = null;

try {
  fs.mkdirSync(outDir, { recursive: true });
  browser = await chromium.launch({
    headless: true,
    args: ['--no-sandbox'],
    executablePath: process.env.SAAS_CHROMIUM_PATH || undefined,
  });
  context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
    acceptDownloads: true,
    serviceWorkers: 'block',
  });

  const recordBlocked = (message) => {
    if (blocked.length < 50) blocked.push(message);
  };
  await context.route('**/*', async (route) => {
    const request = route.request();
    const url = request.url();
    const scheme = schemeOf(url);
    const noHash = stripHash(url);
    let requestPage = null;
    try { requestPage = request.frame()?.page?.() || null; } catch { /* no frame */ }

    const isMainNavigation = request.isNavigationRequest()
      && request.resourceType() === 'document'
      && (noHash === mainNoHash || (obsNoHash !== null && noHash === obsNoHash));
    if (isMainNavigation || ['data', 'blob', 'about'].includes(scheme)) {
      await route.continue().catch(() => {});
      return;
    }
    if (scheme === 'file' && requestPage === editorPage && request.resourceType() !== 'document') {
      try {
        const filePath = path.resolve(fileURLToPath(new URL(url)));
        if (isInside(editorDir, filePath)) {
          await route.continue().catch(() => {});
          return;
        }
      } catch { /* fall through to block */ }
    }
    recordBlocked(`blocked ${request.resourceType()} request: ${url.slice(0, 160)}`);
    await route.abort('blockedbyclient').catch(() => {});
  });
  if (typeof context.routeWebSocket === 'function') {
    await context.routeWebSocket(/.*/, (ws) => {
      recordBlocked(`blocked websocket: ${ws.url()}`);
      try { ws.close(); } catch { /* already closed */ }
    });
  }

  editorPage = await context.newPage();
  editorPage.on('pageerror', (error) => editorErrors.push(firstLine(error)));
  editorPage.on('console', (message) => {
    if (message.type() === 'error') editorConsoleErrors.push(message.text().slice(0, 300));
  });

  async function waitReady(page) {
    await page.waitForFunction(
      () => document.documentElement.getAttribute('data-sf-ready') === '1'
        && window.SF && SF.files && SF.test && SF.store,
      undefined,
      { timeout: 20000 },
    );
    await page.evaluate(async () => {
      try {
        if (document.fonts?.ready) {
          await Promise.race([document.fonts.ready.catch(() => {}), new Promise((r) => setTimeout(r, 1000))]);
        }
      } catch { /* fonts unavailable */ }
      await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
    });
  }

  async function clickDownload(selector, savePath = null) {
    const [download] = await Promise.all([
      editorPage.waitForEvent('download', { timeout: 20000 }),
      editorPage.click(selector),
    ]);
    const filename = download.suggestedFilename();
    let filePath = savePath;
    if (filePath) {
      await fs.promises.mkdir(path.dirname(filePath), { recursive: true });
      await download.saveAs(filePath);
    } else {
      filePath = await download.path();
      assert.ok(filePath, `no downloaded file path for ${filename}`);
    }
    return { filename, path: filePath, text: await fs.promises.readFile(filePath, 'utf8') };
  }

  async function selectAssetsTab() {
    const tab = editorPage.locator('#sf-left-tabs [data-sf-tab="assets"]').first();
    await tab.waitFor({ state: 'visible', timeout: 5000 });
    await tab.click();
    await editorPage.locator('#sf-tab-panel-assets').waitFor({ state: 'visible', timeout: 5000 });
  }

  await editorPage.goto(mainUrl, { waitUntil: 'load', timeout: 30000 });
  await waitReady(editorPage);

  await step('capture untouched default OBS download', async () => {
    fs.rmSync(defaultObsPath, { force: true });
    const download = await clickDownload('#sf-btn-obs', defaultObsPath);
    assert.match(download.filename, /\.obs\.html$/i, `default OBS filename: ${download.filename}`);
    assert.ok(download.text.length > 0, 'default OBS download is empty');
    assert.ok(fs.existsSync(defaultObsPath) && fs.statSync(defaultObsPath).size > 0, 'default.obs.html was not saved');
  });

  await step('actual JSON download matches current project', async () => {
    const download = await clickDownload('#sf-btn-export');
    assert.match(download.filename, /\.json$/i, `JSON filename: ${download.filename}`);
    const exported = JSON.parse(download.text);
    const current = await editorPage.evaluate(() => SF.test.getProject());
    assert.equal(exported.version, 1, 'exported project version');
    assert.equal(exported.meta?.width, 1920, 'exported project width');
    assert.equal(exported.meta?.height, 1080, 'exported project height');
    assert.deepStrictEqual(exported, current, 'downloaded JSON differs from SF.test.getProject()');
  });

  let imageAsset;
  let fontAsset;
  let imageItemId;
  let textFixture;
  let baselineProject;

  await step('upload image + font, insert image and persist reload', async () => {
    const before = await editorPage.evaluate(() => SF.test.getProject());
    const beforeImages = before.assets.images.length;
    const beforeFonts = before.assets.fonts.length;
    const beforeItems = before.items.length;

    await selectAssetsTab();
    await editorPage.locator('#sf-asset-file').setInputFiles([
      { name: 'qa-sample.png', mimeType: 'image/png', buffer: IMAGE_PNG },
    ]);
    await editorPage.waitForFunction(
      (count) => SF.test.getProject().assets.images.length === count + 1,
      beforeImages,
      { timeout: 10000 },
    );
    const afterImage = await editorPage.evaluate(() => SF.test.getProject());
    imageAsset = afterImage.assets.images.find((asset) => asset.name === 'qa-sample.png');
    assert.ok(imageAsset, 'uploaded image asset not found');
    assert.match(imageAsset.id, /^img_/, 'image asset id prefix');
    assert.match(imageAsset.dataUrl, /^data:image\/png[;,]/, 'image data URL');
    assert.ok(imageAsset.width > 0 && imageAsset.height > 0, 'image dimensions not captured');
    await editorPage.locator(`.sf-asset-row[data-asset-id="${imageAsset.id}"]`).waitFor({ state: 'visible', timeout: 5000 });

    await editorPage.locator('#sf-asset-file').setInputFiles([
      { name: fontName, mimeType: fontMime, buffer: fontBuffer },
    ]);
    await editorPage.waitForFunction(
      (count) => SF.test.getProject().assets.fonts.length === count + 1,
      beforeFonts,
      { timeout: 10000 },
    );
    const afterFont = await editorPage.evaluate(() => SF.test.getProject());
    fontAsset = afterFont.assets.fonts.find((asset) => asset.name === fontName) || afterFont.assets.fonts[afterFont.assets.fonts.length - 1];
    assert.ok(fontAsset, 'uploaded font asset not found');
    assert.match(fontAsset.id, /^fnt_/, 'font asset id prefix');
    assert.equal(fontAsset.family, `SF_${fontAsset.id}`, 'font family naming');
    assert.match(fontAsset.dataUrl, /^data:/, 'font data URL');
    await editorPage.locator(`.sf-asset-row[data-asset-id="${fontAsset.id}"]`).waitFor({ state: 'visible', timeout: 5000 });

    const fontsListed = await editorPage.evaluate(async (family) => {
      try { await document.fonts.load(`16px "${family}"`); } catch { /* check list */ }
      try { await document.fonts.ready; } catch { /* ignore */ }
      return [...document.fonts].some((face) => face.family.replace(/^["']|["']$/g, '') === family);
    }, fontAsset.family);
    assert.equal(fontsListed, true, 'uploaded font was not registered in document.fonts');

    const imageRow = editorPage.locator(`.sf-asset-row[data-asset-id="${imageAsset.id}"]`);
    await imageRow.waitFor({ state: 'visible', timeout: 5000 });
    await imageRow.getByRole('button', { name: /insert/i }).first().click();
    await editorPage.waitForFunction(
      ({ count, assetId }) => {
        const items = SF.test.getProject().items;
        return items.length === count + 1 && items.some((item) => item.type === 'image' && item.image?.assetId === assetId);
      },
      { count: beforeItems, assetId: imageAsset.id },
      { timeout: 10000 },
    );
    const afterInsert = await editorPage.evaluate(() => SF.test.getProject());
    const imageItem = afterInsert.items.find((item) => item.type === 'image' && item.image?.assetId === imageAsset.id);
    assert.ok(imageItem, 'inserted image item not found');
    imageItemId = imageItem.id;

    textFixture = await editorPage.evaluate(({ payload, fontFamily }) => {
      const draftId = (SF.store.get().items.find((item) => item.type === 'text' && !item.hidden) || {}).id || null;
      SF.store.update('QA hostile text fixture', (draft) => {
        let item = draftId ? draft.items.find((entry) => entry.id === draftId) : null;
        if (!item) {
          item = SF.schema.newItem('text');
          draft.items.push(item);
        }
        item.name = 'QA hostile text fixture';
        item.hidden = false;
        item.locked = false;
        item.opacity = 1;
        item.text.content = payload;
        item.text.fontFamily = fontFamily;
      }, { history: false, source: 'qa' });
      const item = SF.store.get().items.find((entry) => entry.name === 'QA hostile text fixture');
      return { id: item?.id || null, content: item?.text?.content ?? null };
    }, { payload: PAYLOAD, fontFamily: fontAsset.family });
    assert.ok(textFixture.id, 'text fixture item missing');
    assert.equal(textFixture.content, PAYLOAD, 'text fixture content mismatch');

    await editorPage.evaluate(() => { if (typeof SF.store.flush === 'function') SF.store.flush(); });
    const beforeReload = await editorPage.evaluate(() => SF.test.getProject());
    await editorPage.reload({ waitUntil: 'load', timeout: 30000 });
    await waitReady(editorPage);
    const afterReload = await editorPage.evaluate(() => SF.test.getProject());
    baselineProject = afterReload;

    assert.deepStrictEqual(afterReload, beforeReload, 'project did not persist identically across reload');
    assert.ok(afterReload.assets.images.some((asset) => asset.id === imageAsset.id && asset.name === 'qa-sample.png'), 'image asset missing after reload');
    assert.ok(afterReload.assets.fonts.some((asset) => asset.id === fontAsset.id && asset.family === fontAsset.family), 'font asset missing after reload');
    assert.equal(afterReload.items.find((item) => item.id === textFixture.id)?.text?.content, PAYLOAD, 'hostile text content lost after reload');
    assert.equal(afterReload.items.find((item) => item.id === imageItemId)?.image?.assetId, imageAsset.id, 'inserted image item lost after reload');

    await selectAssetsTab();
    await editorPage.locator(`.sf-asset-row[data-asset-id="${imageAsset.id}"]`).waitFor({ state: 'visible', timeout: 5000 });
    await editorPage.locator(`.sf-asset-row[data-asset-id="${fontAsset.id}"]`).waitFor({ state: 'visible', timeout: 5000 });
    await editorPage.waitForFunction((imageId) => {
      const root = document.querySelector(`[data-sf-item-id="${imageId}"]`);
      const img = root && (root.tagName === 'IMG' ? root : root.querySelector('img'));
      return !!img && img.complete && img.naturalWidth > 0;
    }, imageItemId, { timeout: 10000 });
    const editorState = await editorPage.evaluate(({ textId, payload }) => {
      const root = document.querySelector(`[data-sf-item-id="${textId}"]`);
      return {
        text: root ? root.textContent : null,
        injected: root ? root.querySelectorAll('script,img').length : -1,
        xss: window.__SF_XSS__ ?? null,
      };
    }, { textId: textFixture.id, payload: PAYLOAD });
    assert.equal(editorState.text, PAYLOAD, 'editor text rendering changed hostile payload');
    assert.equal(editorState.injected, 0, 'hostile text created element nodes in editor');
    assert.equal(editorState.xss, null, 'hostile text executed in editor');
  });

  await step('reject malformed, bad-version and dangling-reference imports atomically', async () => {
    const clone = () => JSON.parse(JSON.stringify(baselineProject));
    const withTrack = clone();
    withTrack.timeline.tracks.push({ id: 'trk_qa_dangling', itemId: 'itm_qa_dangling', property: 'x', keys: [] });
    const withEvent = clone();
    withEvent.events.push({
      id: 'evt_qa_dangling', name: 'QA dangling ref', enabled: true,
      trigger: { type: 'manual', minBits: 1 }, conditions: [],
      actions: [{ type: 'setItem', itemId: 'itm_qa_dangling', prop: 'visible', value: true }],
    });
    const withBadImage = clone();
    const badImageItem = withBadImage.items.find((item) => item.id === imageItemId);
    assert.ok(badImageItem, 'fixture image item missing');
    badImageItem.image.assetId = 'img_qa_dangling';
    badImageItem.image.src = '';
    const withDuplicate = clone();
    withDuplicate.items.push({ ...clone().items[0] });
    const withoutVersion = clone();
    delete withoutVersion.version;

    const cases = [
      ['malformed JSON', '{"version":1,"meta":'],
      ['non-object JSON', '[]'],
      ['missing version', JSON.stringify(withoutVersion)],
      ['wrong version 2', JSON.stringify({ ...clone(), version: 2 })],
      ['dangling timeline item reference', JSON.stringify(withTrack)],
      ['dangling event action reference', JSON.stringify(withEvent)],
      ['dangling image asset reference', JSON.stringify(withBadImage)],
      ['duplicate item id', JSON.stringify(withDuplicate)],
    ];
    for (const [label, text] of cases) {
      const result = await editorPage.evaluate(async (raw) => {
        const before = JSON.stringify(SF.test.getProject());
        let threw = false;
        let message = '';
        try {
          await SF.files.importJSON(raw);
        } catch (error) {
          threw = true;
          message = String(error?.message || error);
        }
        const after = JSON.stringify(SF.test.getProject());
        return { threw, message, unchanged: before === after };
      }, text);
      assert.equal(result.threw, true, `${label} import was not rejected`);
      assert.equal(result.unchanged, true, `${label} modified the project despite rejection`);
    }
    const afterBad = await editorPage.evaluate(() => SF.test.getProject());
    assert.deepStrictEqual(afterBad, baselineProject, 'project changed after rejected imports');
  });

  await step('importJSON round-trip preserves exported project', async () => {
    const download = await clickDownload('#sf-btn-export');
    const exported = JSON.parse(download.text);
    assert.deepStrictEqual(exported, baselineProject, 'fixture JSON export differs from project');
    assert.ok(exported.assets.images.some((asset) => asset.id === imageAsset.id), 'export missing image asset');
    assert.ok(exported.assets.fonts.some((asset) => asset.id === fontAsset.id), 'export missing font asset');
    assert.ok(exported.items.some((item) => item.type === 'text' && item.text?.content === PAYLOAD), 'export missing hostile text');

    await editorPage.evaluate((id) => SF.store.setSelection([id]), imageItemId);
    await editorPage.evaluate(() => {
      SF.store.update('QA temporary rename', (draft) => { draft.meta.name = 'QA temporary replace target'; }, { history: false, source: 'qa' });
    });
    const changed = await editorPage.evaluate(() => SF.test.getProject());
    assert.notEqual(changed.meta.name, exported.meta.name, 'temporary rename did not apply');

    const imported = await editorPage.evaluate(async (raw) => {
      await SF.files.importJSON(raw);
      return { project: SF.test.getProject(), selection: SF.test.getSelection() };
    }, download.text);
    assert.deepStrictEqual(imported.project, exported, 'importJSON round-trip did not restore the exported project');
    assert.deepStrictEqual(imported.selection, [], 'importJSON did not clear selection');
    baselineProject = imported.project;
  });

  await step('OBS export preserves closing-script text and renders assets/font without errors', async () => {
    fs.rmSync(fixtureObsPath, { force: true });
    const download = await clickDownload('#sf-btn-obs', fixtureObsPath);
    assert.match(download.filename, /\.obs\.html$/i, `OBS filename: ${download.filename}`);
    assert.ok(download.text.length > 0, 'fixture OBS download is empty');
    assert.ok(!download.text.includes(PAYLOAD), 'raw hostile text appears unescaped in OBS HTML');
    assert.ok(!download.text.includes('</script><script>window.__SF_XSS__'), 'project text closed the export script tag');

    let obsPage;
    const obsErrors = [];
    const obsConsoleErrors = [];
    try {
      obsNoHash = stripHash(pathToFileURL(fixtureObsPath).href);
      obsPage = await context.newPage();
      obsPage.on('pageerror', (error) => obsErrors.push(firstLine(error)));
      obsPage.on('console', (message) => {
        if (message.type() === 'error') obsConsoleErrors.push(message.text().slice(0, 300));
      });
      await obsPage.goto(pathToFileURL(fixtureObsPath).href, { waitUntil: 'load', timeout: 30000 });
      await obsPage.waitForFunction(() => !!window.__SF_OBS__, undefined, { timeout: 15000 });
      await obsPage.waitForFunction(({ textId, imageId }) => {
        const textRoot = document.querySelector(`[data-sf-item-id="${textId}"]`);
        const imgRoot = document.querySelector(`[data-sf-item-id="${imageId}"]`);
        const img = imgRoot && (imgRoot.tagName === 'IMG' ? imgRoot : imgRoot.querySelector('img'));
        return !!textRoot && !!img && img.complete && img.naturalWidth > 0;
      }, { textId: textFixture.id, imageId: imageItemId }, { timeout: 15000 });
      const state = await obsPage.evaluate(async ({ payload, textId, imageId, fontFamily }) => {
        try { await document.fonts.ready; } catch { /* ignore */ }
        const stage = document.querySelector('#sf-obs-stage');
        const textRoot = document.querySelector(`[data-sf-item-id="${textId}"]`);
        const textEl = [...document.querySelectorAll('.sf-item-text')].find((el) => el.textContent === payload) || textRoot;
        const imgRoot = document.querySelector(`[data-sf-item-id="${imageId}"]`);
        const img = imgRoot && (imgRoot.tagName === 'IMG' ? imgRoot : imgRoot.querySelector('img'));
        const families = [...document.fonts].map((face) => face.family.replace(/^["']|["']$/g, ''));
        const textStyle = textEl ? getComputedStyle(textEl) : null;
        const bgAlpha = (color) => {
          if (!color || color === 'transparent' || color === 'none') return 0;
          const match = /^rgba?\((.+)\)$/i.exec(color);
          if (!match) return 1;
          const parts = match[1].split(/[\s,/]+/).filter(Boolean);
          return parts.length >= 4 ? Number(parts[3]) : 1;
        };
        return {
          hasObs: !!window.__SF_OBS__,
          hasTrigger: typeof window.__SF_OBS__?.trigger === 'function',
          projectText: window.__SF_OBS__?.project?.items?.find((item) => item.id === textId)?.text?.content ?? null,
          renderedText: textEl ? textEl.textContent : null,
          injectedNodes: textEl ? textEl.querySelectorAll('script,img,iframe,object').length : -1,
          xss: window.__SF_XSS__ ?? null,
          fontFamily: textStyle ? textStyle.fontFamily : null,
          fontListed: families.some((family) => family === fontFamily),
          imgOk: !!img && img.complete && img.naturalWidth > 0
            && !img.classList.contains('sf-item-missing')
            && /^data:image\//.test(img.getAttribute('src') || img.currentSrc || ''),
          stage: stage ? { width: stage.offsetWidth, height: stage.offsetHeight } : null,
          htmlAlpha: bgAlpha(getComputedStyle(document.documentElement).backgroundColor),
          bodyAlpha: bgAlpha(getComputedStyle(document.body).backgroundColor),
        };
      }, { payload: PAYLOAD, textId: textFixture.id, imageId: imageItemId, fontFamily: fontAsset.family });

      assert.equal(state.hasObs, true, 'window.__SF_OBS__ missing');
      assert.equal(state.hasTrigger, true, '__SF_OBS__.trigger missing');
      assert.equal(state.projectText, PAYLOAD, 'OBS project text altered');
      assert.equal(state.renderedText, PAYLOAD, 'OBS rendered text not preserved exactly');
      assert.equal(state.injectedNodes, 0, 'hostile text created markup nodes in OBS render');
      assert.equal(state.xss, null, 'hostile text executed in OBS export');
      assert.ok(state.fontFamily && state.fontFamily.toLowerCase().includes(fontAsset.family.toLowerCase()), `OBS text font-family was ${state.fontFamily}`);
      assert.equal(state.fontListed, true, 'uploaded font was not loaded in OBS export');
      assert.equal(state.imgOk, true, 'uploaded image did not render in OBS export');
      assert.deepStrictEqual(state.stage, { width: 1920, height: 1080 }, 'OBS stage size');
      assert.equal(state.htmlAlpha, 0, 'OBS html background is not transparent');
      assert.equal(state.bodyAlpha, 0, 'OBS body background is not transparent');
      assert.deepStrictEqual(obsErrors, [], 'OBS page errors');
      assert.deepStrictEqual(obsConsoleErrors, [], 'OBS console errors');
    } finally {
      if (obsPage) await obsPage.close().catch(() => {});
      obsNoHash = null;
      fs.rmSync(fixtureObsPath, { force: true });
    }
  });

  await step('no uncaught editor errors or blocked requests', async () => {
    assert.deepStrictEqual(editorErrors, [], 'editor page errors');
    assert.deepStrictEqual(blocked, [], 'blocked network requests');
  });
} catch (error) {
  failed = error;
  console.error(`[FAIL] ${currentStep}: ${error?.message || error}`);
  if (process.exitCode === undefined) process.exitCode = 1;
} finally {
  if (context) await context.close().catch(() => {});
  if (browser) await browser.close().catch(() => {});
}

console.log(`defaultOBS: ${defaultObsPath}`);
if (failed) {
  process.exitCode = 1;
  console.log(`RESULT: FAIL (${passed.length} passed)`);
} else {
  console.log(`RESULT: PASS (${passed.length}/${passed.length})`);
}
