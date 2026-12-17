#!/usr/bin/env node
// Standalone visual smoke check for the experimental StreamForge editor.
//
// Usage:
//   node streamforge-deepseek/visual-check.mjs <editor.html> [options]
//
// Options:
//   --out-dir <dir>           output folder (default: <repo>/tmp/streamforge-qa)
//   --theme-selector <css>    override the accessible-name theme toggle lookup
//   --click <css>             click one selector in each theme/viewport and capture the open panel
//   --click-label <name>      filename suffix for --click captures (default: panel)
//   --timeout <ms>            navigation/action timeout (default: 15000)
//   -h, --help                show this help
//
// The check is deliberately decoupled from the app implementation: it loads the local HTML file
// over file://, blocks all external network traffic, and reports visual/smoke problems as JSON.

import { createHash } from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { chromium } from '../ops/checks/lib/browser-kit.mjs';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(__dirname, '..');
const DEFAULT_OUT_DIR = path.join(REPO_ROOT, 'tmp', 'streamforge-qa');
const VIEWPORTS = [
  { width: 390, height: 844 },
  { width: 1440, height: 900 },
  { width: 320, height: 700 },
  { width: 1280, height: 720 },
];
const THEME_NAME_PATTERN = /theme|light mode|switch to light/i;
const THEME_ROLES = ['button', 'switch', 'checkbox', 'menuitem', 'link', 'tab'];
const ALLOWED_PROTOCOLS = new Set(['file:', 'data:', 'blob:', 'about:']);

function usage() {
  return `Usage: node streamforge-deepseek/visual-check.mjs <editor.html> [options]

Options:
  --out-dir <dir>         Screenshot/report folder (default: ${DEFAULT_OUT_DIR})
  --theme-selector <css>  CSS selector for the theme toggle instead of accessible-name matching
                          (${THEME_NAME_PATTERN})
  --click <css>           Click this one selector in dark and light at each viewport and capture
                          the open panel as <theme>-<width>-<label>.png
  --click-label <name>    Filename suffix for --click captures (default: panel)
  --timeout <ms>          Timeout for navigation and actions (default: 15000)
  -h, --help              Show this help`;
}

function parseCli(argv) {
  const options = {
    htmlPath: null,
    outDir: DEFAULT_OUT_DIR,
    themeSelector: null,
    click: null,
    clickLabel: 'panel',
    timeout: 15000,
  };
  const args = argv.slice(2);
  const valueFor = (arg, i) => {
    if (arg.includes('=')) {
      const value = arg.slice(arg.indexOf('=') + 1);
      if (!value) throw new Error(`Missing value for ${arg.slice(0, arg.indexOf('='))}`);
      return { value, consumed: 0 };
    }
    const value = args[i + 1];
    if (!value || value.startsWith('--')) throw new Error(`Missing value for ${arg}`);
    return { value, consumed: 1 };
  };

  for (let i = 0; i < args.length; i += 1) {
    const arg = args[i];
    const flag = arg.includes('=') ? arg.slice(0, arg.indexOf('=')) : arg;
    if (flag === '-h' || flag === '--help') {
      options.help = true;
    } else if (flag === '--out-dir') {
      const { value, consumed } = valueFor(arg, i);
      options.outDir = path.resolve(process.cwd(), value);
      i += consumed;
    } else if (flag === '--theme-selector' || flag === '--theme-toggle-selector') {
      if (options.themeSelector) throw new Error('--theme-selector may only be given once');
      const { value, consumed } = valueFor(arg, i);
      options.themeSelector = value;
      i += consumed;
    } else if (flag === '--click' || flag === '--click-selector') {
      if (options.click) throw new Error('--click supports only one selector; it may only be given once');
      const { value, consumed } = valueFor(arg, i);
      options.click = value;
      i += consumed;
    } else if (flag === '--click-label') {
      const { value, consumed } = valueFor(arg, i);
      const slug = value.toLowerCase().replace(/[^a-z0-9._-]+/g, '-').replace(/^-+|-+$/g, '');
      if (!slug) throw new Error('--click-label must contain letters or numbers');
      options.clickLabel = slug;
      i += consumed;
    } else if (flag === '--timeout') {
      const { value, consumed } = valueFor(arg, i);
      const timeout = Number(value);
      if (!Number.isFinite(timeout) || timeout < 100) throw new Error('--timeout must be a number of milliseconds (at least 100)');
      options.timeout = Math.round(timeout);
      i += consumed;
    } else if (arg.startsWith('-')) {
      throw new Error(`Unknown option: ${arg}`);
    } else if (!options.htmlPath) {
      options.htmlPath = arg;
    } else {
      throw new Error(`Unexpected positional argument: ${arg}`);
    }
  }
  if (!options.help && !options.htmlPath) throw new Error('An editor HTML path is required');
  return options;
}

function unique(values) {
  return [...new Set(values)];
}

function firstLine(error) {
  return String(error?.message || error).split('\n')[0];
}

async function waitForStable(page, settleMs = 120) {
  await page.evaluate(async () => {
    try {
      if (document.fonts?.ready) {
        await Promise.race([
          document.fonts.ready.catch(() => {}),
          new Promise((resolve) => setTimeout(resolve, 750)),
        ]);
      }
    } catch { /* font loading unavailable */ }
    await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    window.scrollTo(0, 0);
  }).catch(() => {});
  await page.waitForTimeout(settleMs);
}

async function accessibleLabel(locator) {
  return locator.evaluate((element) => {
    const labelledBy = element.getAttribute('aria-labelledby');
    if (labelledBy) {
      const text = labelledBy.split(/\s+/)
        .map((id) => document.getElementById(id)?.textContent || '')
        .join(' ')
        .trim();
      if (text) return text.replace(/\s+/g, ' ').slice(0, 80);
    }
    return (element.getAttribute('aria-label')
      || element.getAttribute('title')
      || element.getAttribute('name')
      || element.innerText
      || element.textContent
      || '').trim().replace(/\s+/g, ' ').slice(0, 80);
  }).catch(() => '');
}

async function findVisibleBySelector(page, selector, timeout) {
  const deadline = Date.now() + Math.min(timeout, 2500);
  do {
    const locator = page.locator(selector);
    const count = await locator.count().catch(() => 0);
    for (let i = 0; i < count; i += 1) {
      const candidate = locator.nth(i);
      const visible = await candidate.isVisible().catch(() => false);
      const enabled = await candidate.isEnabled().catch(() => true);
      if (visible && enabled) {
        return { locator: candidate, matches: count, label: await accessibleLabel(candidate) };
      }
    }
    if (Date.now() < deadline) await page.waitForTimeout(100);
  } while (Date.now() < deadline);
  return null;
}

async function findThemeToggle(page, overrideSelector, timeout) {
  const deadline = Date.now() + Math.min(timeout, 2000);
  do {
    if (overrideSelector) {
      const found = await findVisibleBySelector(page, overrideSelector, 0);
      if (found) return { ...found, method: 'selector', role: null };
    } else {
      for (const role of THEME_ROLES) {
        const locator = page.getByRole(role, { name: THEME_NAME_PATTERN });
        const count = await locator.count().catch(() => 0);
        for (let i = 0; i < count; i += 1) {
          const candidate = locator.nth(i);
          const visible = await candidate.isVisible().catch(() => false);
          const enabled = await candidate.isEnabled().catch(() => true);
          if (visible && enabled) {
            return {
              locator: candidate,
              matches: count,
              label: await accessibleLabel(candidate),
              method: 'accessible-name',
              role,
            };
          }
        }
      }
    }
    if (Date.now() < deadline) await page.waitForTimeout(100);
  } while (Date.now() < deadline);
  return null;
}

async function clickSelector(page, selector, timeout) {
  const found = await findVisibleBySelector(page, selector, timeout);
  if (!found) return { ok: false, error: `No visible enabled element matches selector: ${selector}` };
  try {
    await found.locator.click({ timeout: Math.min(timeout, 5000) });
    await waitForStable(page);
    return { ok: true, matches: found.matches, label: found.label };
  } catch (error) {
    return { ok: false, matches: found.matches, label: found.label, error: firstLine(error) };
  }
}

async function measure(page) {
  return page.evaluate(() => {
    const doc = document.documentElement;
    const body = document.body;
    const clientWidth = doc.clientWidth;
    const clientHeight = window.innerHeight;
    const scrollWidth = Math.max(doc.scrollWidth, body ? body.scrollWidth : 0);

    const describe = (element) => {
      if (!element) return null;
      const tag = element.tagName ? element.tagName.toLowerCase() : String(element.nodeName || '').toLowerCase();
      const id = element.id ? `#${element.id}` : '';
      const cls = [...(element.classList || [])].slice(0, 2).map((value) => `.${value}`).join('');
      const role = element.getAttribute ? element.getAttribute('role') : null;
      const name = (element.getAttribute?.('aria-label')
        || element.getAttribute?.('title')
        || element.getAttribute?.('name')
        || element.innerText
        || element.textContent
        || '').trim().replace(/\s+/g, ' ').slice(0, 70);
      return { selector: `${tag}${id}${cls}`, role: role || null, name };
    };

    const roundRect = (rect) => ({
      left: Math.round(rect.left),
      top: Math.round(rect.top),
      right: Math.round(rect.right),
      bottom: Math.round(rect.bottom),
      width: Math.round(rect.width),
      height: Math.round(rect.height),
    });

    const clippedByOverflowX = (element) => {
      for (let parent = element.parentElement; parent && parent !== doc && parent !== body; parent = parent.parentElement) {
        if (getComputedStyle(parent).overflowX !== 'visible') return true;
      }
      return false;
    };

    const offenders = [];
    if (scrollWidth > clientWidth + 1 && body) {
      for (const element of body.querySelectorAll('*')) {
        const rect = element.getBoundingClientRect();
        if (rect.width <= 0 || rect.height <= 0) continue;
        const overRight = rect.right - clientWidth;
        const overLeft = -rect.left;
        if ((overRight > 1 || overLeft > 1) && !clippedByOverflowX(element)) {
          offenders.push({
            ...describe(element),
            left: Math.round(rect.left),
            right: Math.round(rect.right),
            overflowPx: Math.round(Math.max(overRight, overLeft)),
          });
        }
      }
      offenders.sort((a, b) => b.overflowPx - a.overflowPx);
    }

    const hiddenByAncestor = (element) => {
      for (let current = element; current && current !== doc; current = current.parentElement) {
        if (current.hasAttribute?.('hidden') || current.hasAttribute?.('inert') || current.inert === true) return true;
        if (current.getAttribute?.('aria-hidden') === 'true') return true;
        if (current.tagName === 'DIALOG' && !current.hasAttribute('open')) return true;
        if (current.tagName === 'DETAILS' && !current.hasAttribute('open')) {
          const summary = current.querySelector(':scope > summary');
          if (!summary || !summary.contains(element)) return true;
        }
      }
      return false;
    };

    const hasVisibleOpacity = (element) => {
      for (let current = element; current && current !== doc; current = current.parentElement) {
        if (Number.parseFloat(getComputedStyle(current).opacity) === 0) return false;
      }
      return true;
    };

    const hasHorizontalScrollAncestor = (element) => {
      for (let parent = element.parentElement; parent && parent !== doc; parent = parent.parentElement) {
        const style = getComputedStyle(parent);
        if ((style.overflowX === 'auto' || style.overflowX === 'scroll')
          && parent.scrollWidth > parent.clientWidth + 1) return true;
      }
      return false;
    };

    const insideFixed = (element) => {
      for (let current = element; current && current !== doc; current = current.parentElement) {
        if (getComputedStyle(current).position === 'fixed') return true;
      }
      return false;
    };

    const elementConstraints = (element) => {
      const rect = element.getBoundingClientRect();
      const xReasons = [];
      const yReasons = [];
      const reasons = [];
      const addX = (reason) => {
        if (!xReasons.includes(reason)) xReasons.push(reason);
        if (!reasons.includes(reason)) reasons.push(reason);
      };
      const addY = (reason) => {
        if (!yReasons.includes(reason)) yReasons.push(reason);
        if (!reasons.includes(reason)) reasons.push(reason);
      };

      if (rect.left < -1) addX('left-of-viewport');
      if (rect.right > clientWidth + 1) addX('right-of-viewport');
      if (rect.top < -1) addY('above-viewport');
      if (insideFixed(element) && rect.bottom > clientHeight + 1) addY('below-viewport');

      let clippedBy = null;
      for (let parent = element.parentElement; parent && parent !== doc && parent !== body; parent = parent.parentElement) {
        const parentStyle = getComputedStyle(parent);
        const clipX = parentStyle.overflowX === 'hidden' || parentStyle.overflowX === 'clip';
        const clipY = parentStyle.overflowY === 'hidden' || parentStyle.overflowY === 'clip';
        if (!clipX && !clipY) continue;
        const parentRect = parent.getBoundingClientRect();
        const clippedX = clipX && (rect.left < parentRect.left - 1 || rect.right > parentRect.right + 1);
        const clippedY = clipY && (rect.top < parentRect.top - 1 || rect.bottom > parentRect.bottom + 1);
        if (clippedX || clippedY) {
          if (clippedX) addX('clipped-by-ancestor');
          if (clippedY) addY('clipped-by-ancestor');
          clippedBy = describe(parent);
          break;
        }
      }

      return { rect, reasons, xReasons, yReasons, clippedBy };
    };

    const captureScroll = (element) => {
      const entries = [];
      for (let node = element.parentElement; node; node = node.parentElement) {
        entries.push([node, node.scrollLeft, node.scrollTop]);
      }
      const scrolling = document.scrollingElement || doc;
      return {
        windowX: window.scrollX,
        windowY: window.scrollY,
        scrollingLeft: scrolling.scrollLeft,
        scrollingTop: scrolling.scrollTop,
        entries,
      };
    };

    const restoreScroll = (snapshot) => {
      for (const [node, left, top] of snapshot.entries) {
        node.scrollLeft = left;
        node.scrollTop = top;
      }
      const scrolling = document.scrollingElement || doc;
      scrolling.scrollLeft = snapshot.scrollingLeft;
      scrolling.scrollTop = snapshot.scrollingTop;
      try {
        window.scrollTo({ left: snapshot.windowX, top: snapshot.windowY, behavior: 'instant' });
      } catch {
        window.scrollTo(snapshot.windowX, snapshot.windowY);
      }
    };

    const interactiveSelector = [
      'a[href]', 'button', 'input:not([type="hidden"])', 'select', 'textarea', 'summary',
      '[role="button"]', '[role="link"]', '[role="tab"]', '[role="menuitem"]',
      '[role="switch"]', '[role="checkbox"]', '[role="radio"]',
      '[tabindex]:not([tabindex="-1"])', '[contenteditable]:not([contenteditable="false"])',
    ].join(', ');
    const candidates = body ? [...body.querySelectorAll(interactiveSelector)] : [];
    const seen = new Set();
    const flagged = [];
    let totalControls = 0;

    for (const element of candidates) {
      if (seen.has(element)) continue;
      seen.add(element);
      const style = getComputedStyle(element);
      if (style.display === 'none' || style.visibility === 'hidden' || style.visibility === 'collapse') continue;
      if (hiddenByAncestor(element) || !hasVisibleOpacity(element)) continue;
      const rect = element.getBoundingClientRect();
      if (rect.width < 1 || rect.height < 1) continue;
      totalControls += 1;

      const constraints = elementConstraints(element);
      if (constraints.reasons.length > 0) {
        flagged.push({
          element,
          entry: {
            ...describe(element),
            reasons: [...new Set(constraints.reasons)],
            rect: roundRect(rect),
            clippedBy: constraints.clippedBy,
            scrollableAncestor: hasHorizontalScrollAncestor(element),
          },
          xReasons: constraints.xReasons,
          yReasons: constraints.yReasons,
        });
      }
    }

    const clipped = [];
    const scrollReachable = [];
    for (const check of flagged) {
      const { element, entry, xReasons, yReasons } = check;
      const snapshot = captureScroll(element);
      let after = null;
      try {
        try {
          element.scrollIntoView({ behavior: 'instant', block: 'center', inline: 'center' });
        } catch {
          element.scrollIntoView({ block: 'center', inline: 'center' });
        }
        after = elementConstraints(element);
      } catch {
        after = null;
      } finally {
        restoreScroll(snapshot);
      }

      const initialAxes = [];
      if (xReasons.length > 0) initialAxes.push('x');
      if (yReasons.length > 0) initialAxes.push('y');
      const scrollReachability = { x: null, y: null };
      for (const axis of initialAxes) {
        scrollReachability[axis] = after ? after[`${axis}Reasons`].length === 0 : false;
      }
      const reachable = Boolean(after)
        && initialAxes.length > 0
        && after.reasons.length === 0
        && initialAxes.every((axis) => scrollReachability[axis]);
      if (reachable) {
        scrollReachable.push({
          ...entry,
          scrollReachability,
        });
      } else {
        clipped.push({
          ...entry,
          scrollReachability,
        });
      }
    }

    const blockingClipped = clipped.slice();

    return {
      viewport: { width: clientWidth, height: clientHeight },
      horizontalOverflow: {
        overflow: scrollWidth > clientWidth + 1,
        scrollWidth,
        clientWidth,
        offenders: offenders.slice(0, 10),
      },
      controls: {
        total: totalControls,
        clipped,
        blockingClipped,
        scrollReachable,
      },
    };
  });
}

async function snapshotTheme(page) {
  return page.evaluate(() => {
    const html = document.documentElement;
    const body = document.body;
    const htmlStyle = getComputedStyle(html);
    const bodyStyle = body ? getComputedStyle(body) : htmlStyle;
    let storage = [];
    try {
      for (let i = 0; i < localStorage.length; i += 1) {
        const key = localStorage.key(i);
        if (key && /theme|mode|color/i.test(key)) storage.push([key, localStorage.getItem(key)]);
      }
    } catch { /* storage unavailable on this origin */ }
    storage = storage.sort(([a], [b]) => a.localeCompare(b));
    return {
      colorScheme: bodyStyle.colorScheme || htmlStyle.colorScheme,
      htmlClass: String(html.className || ''),
      bodyClass: String(body?.className || ''),
      htmlDataTheme: html.getAttribute('data-theme'),
      bodyDataTheme: body?.getAttribute('data-theme') ?? null,
      htmlBackground: htmlStyle.backgroundColor,
      bodyBackground: bodyStyle.backgroundColor,
      bodyColor: bodyStyle.color,
      storage,
    };
  });
}

async function captureScreenshot(page, filePath) {
  fs.mkdirSync(path.dirname(filePath), { recursive: true });
  await page.evaluate(() => window.scrollTo(0, 0)).catch(() => {});
  await page.screenshot({
    path: filePath,
    type: 'png',
    fullPage: false,
    animations: 'disabled',
    caret: 'hide',
  });
  const sha256 = createHash('sha256').update(fs.readFileSync(filePath)).digest('hex');
  return { path: filePath, sha256 };
}

function addMeasurementIssues(issues, measurement, meta) {
  if (measurement.horizontalOverflow.overflow) {
    issues.push({
      code: 'horizontal-overflow',
      ...meta,
      message: `Horizontal overflow: ${measurement.horizontalOverflow.scrollWidth}px content in ${measurement.horizontalOverflow.clientWidth}px viewport`,
      offenders: measurement.horizontalOverflow.offenders,
    });
  }
  if (measurement.controls.blockingClipped.length > 0) {
    issues.push({
      code: 'clipped-controls',
      ...meta,
      message: `${measurement.controls.blockingClipped.length} interactive control(s) clipped off screen`,
      controls: measurement.controls.blockingClipped,
    });
  }
}

async function runViewport(browser, options, viewport, fileUrl, outDir, issues, savedScreenshots) {
  const viewportReport = {
    width: viewport.width,
    height: viewport.height,
    themes: {},
  };
  const context = await browser.newContext({
    viewport: { width: viewport.width, height: viewport.height },
    deviceScaleFactor: 1,
    colorScheme: 'dark',
    reducedMotion: 'reduce',
    locale: 'en-US',
    timezoneId: 'UTC',
    serviceWorkers: 'block',
  });
  let activePhase = 'dark';
  const errorLog = { dark: [], light: [] };
  const consoleLog = { dark: [], light: [] };
  const blockedLog = { dark: [], light: [] };

  try {
    await context.routeWebSocket(/.*/, (socket) => {
      blockedLog[activePhase]?.push(`WS ${socket.url()}`);
      try { socket.close(); } catch { /* already closed */ }
    }).catch(() => {});
    await context.route('**/*', async (route) => {
      const request = route.request();
      let url;
      try { url = new URL(request.url()); } catch {
        return route.continue().catch(() => {});
      }
      if (ALLOWED_PROTOCOLS.has(url.protocol)) return route.continue().catch(() => {});
      blockedLog[activePhase]?.push(`${request.method()} ${url.href}`);
      return route.abort().catch(() => {});
    });

    const page = await context.newPage();
    page.setDefaultTimeout(options.timeout);
    page.on('pageerror', (error) => {
      errorLog[activePhase]?.push(error?.message || String(error));
    });
    page.on('console', (message) => {
      if (message.type() === 'error') consoleLog[activePhase]?.push(message.text());
    });

    const load = async () => {
      await page.goto(fileUrl, { waitUntil: 'load', timeout: options.timeout });
      await waitForStable(page);
    };

    const capturePhase = async (theme, label = null) => {
      const measurement = await measure(page);
      const namedWidth = page.viewportSize()?.width ?? viewport.width;
      const filename = label ? `${theme}-${namedWidth}-${label}.png` : `${theme}-${namedWidth}.png`;
      const filePath = path.join(outDir, filename);
      const screenshot = await captureScreenshot(page, filePath);
      savedScreenshots.push(screenshot.path);
      const meta = { viewport: `${measurement.viewport.width}x${measurement.viewport.height}`, theme, context: label || 'page' };
      addMeasurementIssues(issues, measurement, meta);
      return { measurement, screenshot };
    };

    // ---- DARK (initial reference look) ----
    activePhase = 'dark';
    await load();
    const viewportSize = page.viewportSize();
    viewportReport.width = viewportSize.width;
    viewportReport.height = viewportSize.height;
    const darkThemeReport = {};
    const darkInitial = await capturePhase('dark');
    darkThemeReport.measurement = darkInitial.measurement;
    darkThemeReport.screenshot = darkInitial.screenshot;
    darkThemeReport.themeSnapshot = await snapshotTheme(page).catch(() => null);

    if (options.click) {
      const clickResult = await clickSelector(page, options.click, options.timeout);
      if (!clickResult.ok) {
        issues.push({
          code: 'click-selector-failed',
          viewport: `${viewportSize.width}x${viewportSize.height}`,
          theme: 'dark',
          context: options.clickLabel,
          message: clickResult.error,
          selector: options.click,
        });
      } else {
        const panel = await capturePhase('dark', options.clickLabel);
        darkThemeReport.panel = {
          click: clickResult,
          measurement: panel.measurement,
          screenshot: panel.screenshot,
        };
      }
      // Reset the page before toggling theme so an open panel cannot affect the base light capture.
      activePhase = 'dark';
      await load();
    }

    // ---- LIGHT (click the theme toggle) ----
    activePhase = 'light';
    const toggleBefore = await snapshotTheme(page).catch(() => null);
    const toggle = await findThemeToggle(page, options.themeSelector, options.timeout);
    const toggleReport = {
      found: Boolean(toggle),
      clicked: false,
      method: toggle?.method || null,
      role: toggle?.role || null,
      accessibleName: toggle?.label || null,
      selectorOverride: options.themeSelector || null,
      pattern: String(THEME_NAME_PATTERN),
      before: toggleBefore,
      afterClick: null,
      afterEmulateLight: null,
      error: null,
    };
    let fallbackEmulated = false;

    if (!toggle) {
      issues.push({
        code: 'theme-toggle-missing',
        viewport: `${viewportSize.width}x${viewportSize.height}`,
        theme: 'light',
        message: options.themeSelector
          ? `No visible enabled theme toggle for selector: ${options.themeSelector}`
          : `No visible enabled theme toggle with accessible name matching ${THEME_NAME_PATTERN}`,
        selectorOverride: options.themeSelector || null,
      });
    } else {
      try {
        await toggle.locator.click({ timeout: Math.min(options.timeout, 5000) });
        toggleReport.clicked = true;
        await waitForStable(page);
        toggleReport.afterClick = await snapshotTheme(page).catch(() => null);
      } catch (error) {
        toggleReport.error = firstLine(error);
        issues.push({
          code: 'theme-toggle-click-failed',
          viewport: `${viewportSize.width}x${viewportSize.height}`,
          theme: 'light',
          message: toggleReport.error,
          selectorOverride: options.themeSelector || null,
        });
      }
    }

    // Only use prefers-color-scheme as a fallback when the toggle itself could not be clicked, so a
    // silently broken toggle cannot look like a successful light theme switch.
    if (!toggleReport.clicked) {
      try {
        await page.emulateMedia({ colorScheme: 'light', reducedMotion: 'reduce' });
        fallbackEmulated = true;
        await waitForStable(page);
        toggleReport.afterEmulateLight = await snapshotTheme(page).catch(() => null);
      } catch (error) {
        toggleReport.error = toggleReport.error || firstLine(error);
      }
    }

    const beforeState = toggleBefore ? JSON.stringify(toggleBefore) : null;
    const afterClickState = toggleReport.afterClick ? JSON.stringify(toggleReport.afterClick) : null;
    toggleReport.stateChanged = Boolean(toggleReport.clicked && beforeState && afterClickState && beforeState !== afterClickState);
    toggleReport.fallbackEmulated = fallbackEmulated;

    const lightThemeReport = {};
    const lightBase = await capturePhase('light');
    lightThemeReport.measurement = lightBase.measurement;
    lightThemeReport.screenshot = lightBase.screenshot;
    lightThemeReport.themeToggle = toggleReport;
    lightThemeReport.themeSnapshot = await snapshotTheme(page).catch(() => null);

    if (toggleReport.clicked
      && darkThemeReport.screenshot?.sha256 === lightThemeReport.screenshot?.sha256) {
      issues.push({
        code: 'theme-toggle-no-visible-change',
        viewport: `${viewportSize.width}x${viewportSize.height}`,
        theme: 'light',
        message: 'Theme toggle clicked, but the dark and light screenshots are pixel-identical',
      });
    }

    if (options.click) {
      const clickResult = await clickSelector(page, options.click, options.timeout);
      if (!clickResult.ok) {
        issues.push({
          code: 'click-selector-failed',
          viewport: `${viewportSize.width}x${viewportSize.height}`,
          theme: 'light',
          context: options.clickLabel,
          message: clickResult.error,
          selector: options.click,
        });
      } else {
        const panel = await capturePhase('light', options.clickLabel);
        lightThemeReport.panel = {
          click: clickResult,
          measurement: panel.measurement,
          screenshot: panel.screenshot,
        };
      }
    }

    const darkErrors = unique(errorLog.dark);
    const lightErrors = unique(errorLog.light);
    const darkConsole = unique(consoleLog.dark);
    const lightConsole = unique(consoleLog.light);
    const darkBlocked = unique(blockedLog.dark);
    const lightBlocked = unique(blockedLog.light);

    darkThemeReport.pageErrors = darkErrors;
    darkThemeReport.consoleErrors = darkConsole;
    darkThemeReport.blockedRequests = darkBlocked;
    lightThemeReport.pageErrors = lightErrors;
    lightThemeReport.consoleErrors = lightConsole;
    lightThemeReport.blockedRequests = lightBlocked;

    if (darkErrors.length > 0) {
      issues.push({
        code: 'page-errors',
        viewport: `${viewportSize.width}x${viewportSize.height}`,
        theme: 'dark',
        message: `${darkErrors.length} uncaught page error(s)`,
        errors: darkErrors,
      });
    }
    if (lightErrors.length > 0) {
      issues.push({
        code: 'page-errors',
        viewport: `${viewportSize.width}x${viewportSize.height}`,
        theme: 'light',
        message: `${lightErrors.length} uncaught page error(s)`,
        errors: lightErrors,
      });
    }

    viewportReport.themes.dark = darkThemeReport;
    viewportReport.themes.light = lightThemeReport;
    return viewportReport;
  } catch (error) {
    issues.push({
      code: 'viewport-error',
      viewport: `${viewportReport.width || '?'}x${viewportReport.height || '?'}`,
      message: firstLine(error),
    });
    return viewportReport.width ? viewportReport : null;
  } finally {
    await context.close().catch(() => {});
  }
}

function formatStateLine(vp, theme, state) {
  if (!state) return `  ${theme.padEnd(5)} ${vp.width}x${vp.height}: not captured`;
  const overflow = state.measurement.horizontalOverflow;
  const controls = state.measurement.controls;
  const parts = [
    `overflow=${overflow.overflow ? `${overflow.scrollWidth}>${overflow.clientWidth}` : 'none'}`,
    `clipped=${controls.clipped.length} (blocking=${controls.blockingClipped.length}/${controls.total})`,
    `pageErrors=${state.pageErrors?.length ?? 0}`,
    `consoleErrors=${state.consoleErrors?.length ?? 0}`,
    `blocked=${state.blockedRequests?.length ?? 0}`,
  ];
  return `  ${theme.padEnd(5)} ${vp.width}x${vp.height}: ${parts.join(' ')} -> ${path.relative(process.cwd(), state.screenshot.path)}`;
}

function formatPanelLine(vp, theme, panel, label) {
  if (!panel) return null;
  const overflow = panel.measurement.horizontalOverflow;
  const controls = panel.measurement.controls;
  return `  ${theme.padEnd(5)} ${vp.width}x${vp.height} [${label}]: `
    + `overflow=${overflow.overflow ? `${overflow.scrollWidth}>${overflow.clientWidth}` : 'none'} `
    + `clipped=${controls.clipped.length} (blocking=${controls.blockingClipped.length}/${controls.total}) `
    + `-> ${path.relative(process.cwd(), panel.screenshot.path)}`;
}

async function main() {
  let options;
  try {
    options = parseCli(process.argv);
  } catch (error) {
    console.error(`visual-check: ${firstLine(error)}\n\n${usage()}`);
    process.exitCode = 2;
    return;
  }
  if (options.help) {
    console.log(usage());
    return;
  }

  const htmlPath = path.resolve(process.cwd(), options.htmlPath);
  if (!fs.existsSync(htmlPath) || !fs.statSync(htmlPath).isFile()) {
    console.error(`visual-check: editor HTML not found: ${htmlPath}`);
    process.exitCode = 2;
    return;
  }

  const fileUrl = pathToFileURL(htmlPath).href;
  const outDir = options.outDir;
  fs.mkdirSync(outDir, { recursive: true });

  const issues = [];
  const savedScreenshots = [];
  const report = {
    ok: false,
    file: htmlPath,
    fileUrl,
    outDir,
    viewports: [],
    totals: {},
    issues,
  };

  let browser;
  try {
    browser = await chromium.launch({
      headless: true,
      args: ['--no-sandbox'],
      executablePath: process.env.SAAS_CHROMIUM_PATH || undefined,
    });

    for (const viewport of VIEWPORTS) {
      // A fresh context per viewport keeps storage and theme state isolated; one page at a time.
      const result = await runViewport(browser, options, viewport, fileUrl, outDir, issues, savedScreenshots);
      if (result) report.viewports.push(result);
    }
  } catch (error) {
    issues.push({ code: 'fatal', message: firstLine(error) });
  } finally {
    if (browser) await browser.close().catch(() => {});
  }

  const themeStates = report.viewports.flatMap((viewport) => ['dark', 'light']
    .map((theme) => ({ viewport, theme, state: viewport.themes?.[theme] }))
    .filter((entry) => entry.state));
  const allThemeStates = report.viewports.flatMap((viewport) => ['dark', 'light']
    .flatMap((theme) => {
      const state = viewport.themes?.[theme];
      if (!state) return [];
      return [state, ...(state.panel ? [state.panel] : [])];
    }));

  const completedViewports = report.viewports.filter((viewport) => Boolean(
    viewport.themes?.dark && viewport.themes?.light,
  )).length;

  report.totals = {
    expectedViewports: VIEWPORTS.length,
    completedViewports,
    screenshots: savedScreenshots.length,
    pageErrors: themeStates.reduce((sum, entry) => sum + (entry.state.pageErrors?.length || 0), 0),
    consoleErrors: themeStates.reduce((sum, entry) => sum + (entry.state.consoleErrors?.length || 0), 0),
    blockedRequests: themeStates.reduce((sum, entry) => sum + (entry.state.blockedRequests?.length || 0), 0),
    overflowCases: allThemeStates.filter((state) => state.measurement.horizontalOverflow.overflow).length,
    clippedControls: allThemeStates.reduce((sum, state) => sum + state.measurement.controls.clipped.length, 0),
    blockingClippedControls: allThemeStates.reduce((sum, state) => sum + state.measurement.controls.blockingClipped.length, 0),
    issues: issues.length,
  };
  report.ok = issues.length === 0 && report.totals.completedViewports === VIEWPORTS.length;

  const reportPath = path.join(outDir, 'report.json');
  fs.writeFileSync(reportPath, `${JSON.stringify(report, null, 2)}\n`);

  console.log('StreamForge visual check');
  console.log(`HTML: ${fileUrl}`);
  console.log(`Screenshots: ${savedScreenshots.length} in ${outDir}`);
  for (const viewport of report.viewports) {
    for (const theme of ['dark', 'light']) {
      const state = viewport.themes?.[theme];
      console.log(formatStateLine(viewport, theme, state));
      if (state?.panel) {
        console.log(formatPanelLine(viewport, theme, state.panel, options.clickLabel));
      }
    }
  }
  console.log(`Totals: ${JSON.stringify(report.totals)}`);
  console.log(`Report: ${reportPath}`);
  if (issues.length > 0) {
    console.log(`Issues (${issues.length}):`);
    for (const issue of issues) {
      const where = [issue.viewport, issue.theme, issue.context].filter(Boolean).join(' ');
      const detail = Array.isArray(issue.errors) && issue.errors.length > 0
        ? `: ${issue.errors.join(' | ')}`
        : '';
      console.log(`  - [${issue.code}]${where ? ` (${where})` : ''}: ${issue.message}${detail}`);
    }
  }
  console.log(report.ok ? 'RESULT: PASS' : 'RESULT: FAIL');
  process.exitCode = report.ok ? 0 : 1;
}

await main();
