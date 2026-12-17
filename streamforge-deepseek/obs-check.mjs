#!/usr/bin/env node
// Black-box check for a standalone exported StreamForge OBS overlay HTML file.
// Usage: node streamforge-deepseek/obs-check.mjs <exported-overlay.html>
// Runs one headless Chromium, blocks all external/file subresource traffic, and
// checks transparency, scroll, editor UI leaks, media errors and visible content
// at 1920x1080 and 960x540. Writes tmp/streamforge-qa/obs-{width}.png.

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { chromium } from '../ops/checks/lib/browser-kit.mjs';

const VIEWPORTS = [
  { width: 1920, height: 1080 },
  { width: 960, height: 540 },
];
const scriptDir = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(scriptDir, '..');
const outDir = path.join(repoRoot, 'tmp', 'streamforge-qa');

const htmlArg = process.argv[2];
if (!htmlArg || htmlArg === '-h' || htmlArg === '--help') {
  console.error('Usage: node streamforge-deepseek/obs-check.mjs <path-to-exported-overlay.html>');
  process.exit(htmlArg ? 0 : 2);
}
const htmlPath = path.resolve(process.cwd(), htmlArg);
if (!fs.existsSync(htmlPath) || !fs.statSync(htmlPath).isFile()) {
  console.error(`Not a local HTML file: ${htmlPath}`);
  process.exit(2);
}
const mainUrl = pathToFileURL(htmlPath).href;
const stripHash = (url) => url.split('#')[0];
const mainNoHash = stripHash(mainUrl);
const schemeOf = (url) => {
  const match = /^([a-z][a-z0-9+.-]*):/i.exec(url);
  return match ? match[1].toLowerCase() : '';
};
const alphaOf = (color) => {
  if (!color || color === 'transparent' || color === 'none') return 0;
  const rgb = /^rgba?\((.+)\)$/i.exec(color);
  if (rgb) {
    const parts = rgb[1].split(/[\s,/]+/).filter(Boolean);
    return parts.length >= 4 ? Number(parts[3]) : 1;
  }
  const hex = /^#([0-9a-f]{4}|[0-9a-f]{8})$/i.exec(color);
  if (hex) {
    const value = hex[1].length === 4 ? hex[1][3] + hex[1][3] : hex[1].slice(6);
    return parseInt(value, 16) / 255;
  }
  const slash = /\/([^)]+)\)$/.exec(color);
  if (slash) return Number(slash[1].trim());
  return 1;
};

const results = [];
let browser;
try {
  fs.mkdirSync(outDir, { recursive: true });
  browser = await chromium.launch({
    headless: true,
    args: ['--no-sandbox'],
    executablePath: process.env.SAAS_CHROMIUM_PATH || undefined,
  });

  for (const { width, height } of VIEWPORTS) {
    const context = await browser.newContext({
      viewport: { width, height },
      deviceScaleFactor: 1,
    });
    try {
      const page = await context.newPage();
      const blocked = new Set();
      const pageErrors = [];
      const mediaFailures = new Set();
      const recordBlocked = (message) => {
        if (blocked.size < 50) blocked.add(message);
      };

      const isMainDocument = (request) => {
        try {
          return request.isNavigationRequest()
            && request.frame() === page.mainFrame()
            && request.resourceType() === 'document'
            && stripHash(request.url()) === mainNoHash;
        } catch {
          return false;
        }
      };
      const isLocalInline = (url) => ['data', 'blob', 'about'].includes(schemeOf(url));

      page.on('pageerror', (error) => {
        pageErrors.push(String(error?.stack || error?.message || error).split('\n')[0]);
      });

      await page.route('**/*', async (route) => {
        const request = route.request();
        const url = request.url();
        if (isMainDocument(request) || isLocalInline(url)) {
          await route.continue().catch(() => {});
          return;
        }
        recordBlocked(`blocked ${request.resourceType()} request: ${url}`);
        await route.abort('blockedbyclient').catch(() => {});
      });

      page.on('request', (request) => {
        const url = request.url();
        if (isMainDocument(request) || isLocalInline(url)) return;
        if (['http', 'https', 'ws', 'wss', 'file'].includes(schemeOf(url))) {
          recordBlocked(`blocked ${request.resourceType()} request: ${url}`);
        }
      });

      let wsRouted = false;
      if (typeof page.routeWebSocket === 'function') {
        wsRouted = true;
        await page.routeWebSocket(/.*/, (ws) => {
          recordBlocked(`blocked websocket: ${ws.url()}`);
          try { ws.close(); } catch { /* already closed */ }
        });
      }
      page.on('websocket', (ws) => {
        recordBlocked(`blocked websocket: ${ws.url()}`);
        if (!wsRouted) {
          try { ws.close(); } catch { /* best effort on older Playwright */ }
        }
      });

      page.on('requestfailed', (request) => {
        const type = request.resourceType();
        if (type !== 'image' && type !== 'media') return;
        const failure = request.failure()?.errorText || 'failed';
        mediaFailures.add(`failed ${type}: ${request.url().slice(0, 160)} (${failure})`);
      });
      page.on('response', (response) => {
        const type = response.request().resourceType();
        if ((type === 'image' || type === 'media') && response.status() >= 400) {
          mediaFailures.add(`HTTP ${response.status()} ${type}: ${response.url().slice(0, 160)}`);
        }
      });

      await page.addInitScript((guardWebSocket) => {
        window.__obsUnhandled = [];
        window.addEventListener('unhandledrejection', (event) => {
          const reason = event.reason;
          window.__obsUnhandled.push(String((reason && (reason.stack || reason.message)) || reason));
        });
        if (guardWebSocket && window.WebSocket) {
          const Native = window.WebSocket;
          const Blocked = function (url) {
            window.__obsBlockedWs = (window.__obsBlockedWs || []).concat(String(url));
            throw new Error('WebSocket blocked by obs-check');
          };
          Blocked.prototype = Native.prototype;
          for (const key of ['CONNECTING', 'OPEN', 'CLOSING', 'CLOSED']) Blocked[key] = Native[key];
          window.WebSocket = Blocked;
        }
      }, !wsRouted);

      await page.goto(mainUrl, { waitUntil: 'load', timeout: 30000 });
      await Promise.race([
        page.evaluate(() => (document.fonts ? document.fonts.ready.then(() => true) : true)).catch(() => false),
        page.waitForTimeout(1500),
      ]);
      await page.evaluate(() => new Promise((resolve) => {
        let settled = false;
        const finish = () => {
          if (settled) return;
          settled = true;
          resolve();
        };
        requestAnimationFrame(() => requestAnimationFrame(finish));
        setTimeout(finish, 500);
      }));
      await page.waitForTimeout(600);

      const failures = [];

      const backgrounds = await page.evaluate(() => {
        const read = (selector) => {
          const element = document.querySelector(selector);
          if (!element) return null;
          return getComputedStyle(element).backgroundColor;
        };
        return { html: read('html'), body: read('body') };
      });
      for (const target of ['html', 'body']) {
        const color = backgrounds[target];
        if (color === null) {
          failures.push(`missing <${target}> element`);
        } else if (alphaOf(color) > 0.001) {
          failures.push(`<${target}> background is not transparent: ${color}`);
        }
      }

      const scroll = await page.evaluate(() => {
        const root = document.documentElement;
        const body = document.body;
        const scrollWidth = Math.max(root.scrollWidth, body ? body.scrollWidth : 0);
        const scrollHeight = Math.max(root.scrollHeight, body ? body.scrollHeight : 0);
        return {
          innerWidth: window.innerWidth,
          innerHeight: window.innerHeight,
          scrollWidth,
          scrollHeight,
        };
      });
      if (scroll.scrollWidth > scroll.innerWidth + 1) {
        failures.push(`horizontal overflow: scrollWidth ${scroll.scrollWidth} > ${scroll.innerWidth}`);
      }
      if (scroll.scrollHeight > scroll.innerHeight + 1) {
        failures.push(`vertical overflow: scrollHeight ${scroll.scrollHeight} > ${scroll.innerHeight}`);
      }

      const editorUi = await page.evaluate(() => {
        const selector = [
          'button', 'input', 'select', 'textarea',
          '[contenteditable=""]', '[contenteditable="true"]',
          '[role="button"]', '[role="toolbar"]', '[role="dialog"]', '[role="menu"]',
          '[role="menubar"]', '[role="tablist"]', '[role="tab"]', '[role="slider"]',
          '[role="textbox"]', '[role="combobox"]', '[role="listbox"]', '[role="switch"]',
          '[role="checkbox"]', '[role="radio"]',
        ].join(',');
        const visible = (element) => {
          const style = getComputedStyle(element);
          if (style.display === 'none' || style.visibility === 'hidden' || style.visibility === 'collapse') return false;
          if (typeof element.checkVisibility === 'function') {
            try {
              if (!element.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true })) return false;
            } catch { /* fall through to manual checks */ }
          }
          let node = element;
          while (node && node.nodeType === 1) {
            const nodeStyle = getComputedStyle(node);
            if (nodeStyle.display === 'none' || nodeStyle.visibility === 'hidden' || Number(nodeStyle.opacity) <= 0.02) return false;
            node = node.parentElement;
          }
          const rect = element.getBoundingClientRect();
          if (rect.width < 2 || rect.height < 2) return false;
          if (rect.right <= 0 || rect.bottom <= 0 || rect.left >= window.innerWidth || rect.top >= window.innerHeight) return false;
          return true;
        };
        const describe = (element) => {
          const tag = element.tagName.toLowerCase();
          const id = element.id ? `#${element.id}` : '';
          const cls = typeof element.className === 'string' && element.className.trim()
            ? `.${element.className.trim().split(/\s+/).slice(0, 2).join('.')}`
            : '';
          const text = (element.getAttribute('aria-label') || element.textContent || '')
            .trim().replace(/\s+/g, ' ').slice(0, 40);
          const value = element.getAttribute('type') ? `[type=${element.getAttribute('type')}]` : '';
          return `<${tag}${value}${id}${cls}>${text ? ` "${text}"` : ''}`;
        };
        const found = [];
        for (const element of document.querySelectorAll(selector)) {
          if (visible(element)) found.push(describe(element));
        }
        return found.slice(0, 20);
      });
      if (editorUi.length > 0) {
        failures.push(`visible editor UI: ${editorUi.join(', ')}`);
      }

      const mediaIssues = await page.evaluate(() => {
        const issues = [];
        const describe = (element) => {
          const tag = element.tagName.toLowerCase();
          const id = element.id ? `#${element.id}` : '';
          const cls = typeof element.className === 'string' && element.className.trim()
            ? `.${element.className.trim().split(/\s+/).slice(0, 2).join('.')}`
            : '';
          const src = element.getAttribute('src') || element.currentSrc || '';
          return `<${tag}${id}${cls}> ${String(src).slice(0, 100)}`;
        };
        for (const image of document.querySelectorAll('img')) {
          const src = image.getAttribute('src') || image.currentSrc;
          if (!src) continue;
          if (image.complete && image.naturalWidth === 0) {
            issues.push(`broken img: ${describe(image)}`);
          }
        }
        for (const element of document.querySelectorAll('video, audio')) {
          const hasSource = element.getAttribute('src') || element.querySelector('source[src]');
          if (!hasSource) continue;
          if (element.error) {
            issues.push(`broken ${element.tagName.toLowerCase()}: ${describe(element)} (error ${element.error.code})`);
          } else if (element.networkState === HTMLMediaElement.NETWORK_NO_SOURCE) {
            issues.push(`broken ${element.tagName.toLowerCase()}: ${describe(element)} (no source)`);
          }
        }
        return issues;
      });
      for (const issue of mediaIssues) mediaFailures.add(issue);

      const unhandled = await page.evaluate(() => (window.__obsUnhandled || []).slice(0, 20));
      for (const error of unhandled) pageErrors.push(`unhandled rejection: ${String(error).split('\n')[0]}`);
      const blockedWs = await page.evaluate(() => (window.__obsBlockedWs || []).slice(0, 20));
      for (const url of blockedWs) recordBlocked(`blocked websocket: ${url}`);

      const screenshotPath = path.join(outDir, `obs-${width}.png`);
      fs.rmSync(screenshotPath, { force: true });
      const shot = await page.screenshot({ path: screenshotPath, omitBackground: true });

      let pixel = null;
      try {
        pixel = await page.evaluate(async (base64) => {
          const bytes = Uint8Array.from(atob(base64), (char) => char.charCodeAt(0));
          let source;
          try {
            source = await createImageBitmap(new Blob([bytes], { type: 'image/png' }));
          } catch {
            const image = new Image();
            await new Promise((resolve, reject) => {
              image.onload = resolve;
              image.onerror = () => reject(new Error('PNG decode failed'));
              image.src = `data:image/png;base64,${base64}`;
            });
            source = image;
          }
          const canvas = document.createElement('canvas');
          canvas.width = source.width;
          canvas.height = source.height;
          const context = canvas.getContext('2d', { willReadFrequently: true });
          context.drawImage(source, 0, 0);
          const data = context.getImageData(0, 0, canvas.width, canvas.height).data;
          let visiblePixels = 0;
          for (let index = 3; index < data.length; index += 4) {
            if (data[index] > 8) visiblePixels++;
          }
          return { width: canvas.width, height: canvas.height, visiblePixels };
        }, shot.toString('base64'));
      } catch {
        pixel = null;
      }

      let sceneDetail;
      let sceneVisible;
      if (pixel) {
        sceneVisible = pixel.visiblePixels >= 100;
        sceneDetail = `${pixel.visiblePixels} opaque pixels in ${pixel.width}x${pixel.height} screenshot`;
        if (pixel.width !== width || pixel.height !== height) {
          failures.push(`screenshot size ${pixel.width}x${pixel.height} does not match ${width}x${height}`);
        }
      } else {
        const domContent = await page.evaluate(() => {
          const editorSelector = [
            'button', 'input', 'select', 'textarea',
            '[contenteditable=""]', '[contenteditable="true"]',
            '[role="button"]', '[role="toolbar"]', '[role="dialog"]', '[role="menu"]',
            '[role="menubar"]', '[role="tablist"]', '[role="tab"]', '[role="slider"]',
            '[role="textbox"]', '[role="combobox"]', '[role="listbox"]', '[role="switch"]',
            '[role="checkbox"]', '[role="radio"]',
          ].join(',');
          const alpha = (color) => {
            if (!color || color === 'transparent' || color === 'none') return 0;
            const match = /^rgba?\((.+)\)$/i.exec(color);
            if (!match) return 1;
            const parts = match[1].split(/[\s,/]+/).filter(Boolean);
            return parts.length >= 4 ? Number(parts[3]) : 1;
          };
          const skip = new Set(['SCRIPT', 'STYLE', 'LINK', 'META', 'HEAD', 'TITLE', 'NOSCRIPT', 'TEMPLATE']);
          const visible = [];
          for (const element of document.querySelectorAll('body *')) {
            if (skip.has(element.tagName)) continue;
            if (element.closest(editorSelector)) continue;
            const style = getComputedStyle(element);
            if (style.display === 'none' || style.visibility === 'hidden' || Number(style.opacity) <= 0.02) continue;
            const rect = element.getBoundingClientRect();
            if (rect.width < 2 || rect.height < 2) continue;
            if (rect.right <= 0 || rect.bottom <= 0 || rect.left >= window.innerWidth || rect.top >= window.innerHeight) continue;
            const hasText = [...element.childNodes].some((node) => node.nodeType === 3 && node.textContent.trim().length > 0);
            const media = ['img', 'canvas', 'svg', 'video', 'picture'].includes(element.tagName.toLowerCase());
            const painted = alpha(style.backgroundColor) > 0.02 || style.backgroundImage !== 'none';
            if (hasText || media || painted) visible.push(element.tagName.toLowerCase());
            if (visible.length >= 10) break;
          }
          return visible;
        });
        sceneVisible = domContent.length > 0;
        sceneDetail = `DOM fallback found ${domContent.length} visible content element(s): ${domContent.join(', ') || 'none'}`;
      }
      if (!sceneVisible) failures.push(`no visible scene content (${sceneDetail})`);

      for (const error of pageErrors) failures.push(`page error: ${error}`);
      for (const issue of mediaFailures) failures.push(`broken media: ${issue}`);
      for (const message of blocked) failures.push(message);

      results.push({
        width,
        height,
        screenshotPath,
        backgrounds,
        scroll,
        editorUi,
        sceneDetail,
        pageErrors,
        media: [...mediaFailures],
        blocked: [...blocked],
        failures,
      });
    } finally {
      await context.close().catch(() => {});
    }
  }
} catch (error) {
  console.error(`obs-check error: ${error?.stack || error}`);
  process.exitCode = 1;
} finally {
  if (browser) await browser.close().catch(() => {});
}

if (results.length > 0) {
  console.log(`obs-check: ${htmlPath}`);
  for (const result of results) {
    const status = result.failures.length === 0 ? 'PASS' : 'FAIL';
    console.log(`[${status}] ${result.width}x${result.height}`);
    console.log(`  backgrounds: html=${result.backgrounds.html} body=${result.backgrounds.body}`);
    console.log(`  scroll: ${result.scroll.scrollWidth}x${result.scroll.scrollHeight} in ${result.scroll.innerWidth}x${result.scroll.innerHeight}`);
    console.log(`  editorUi: ${result.editorUi.length ? result.editorUi.join('; ') : 'none'}`);
    console.log(`  scene: ${result.sceneDetail}`);
    console.log(`  pageErrors: ${result.pageErrors.length ? result.pageErrors.join('; ') : 'none'}`);
    console.log(`  brokenMedia: ${result.media.length ? result.media.join('; ') : 'none'}`);
    console.log(`  blockedRequests: ${result.blocked.length ? result.blocked.join('; ') : 'none'}`);
    console.log(`  screenshot: ${result.screenshotPath}`);
    for (const failure of result.failures) console.log(`  FAIL: ${failure}`);
  }
  const passed = results.length === VIEWPORTS.length && results.every((result) => result.failures.length === 0);
  console.log(`RESULT: ${passed ? 'PASS' : 'FAIL'}`);
  if (!passed) process.exitCode = 1;
}
