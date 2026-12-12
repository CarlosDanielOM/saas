// CACHE_CHECK_BASE=http://127.0.0.1:8080 CACHE_CHECK_SITE=site node ops/checks/origin-cache-headers.mjs
import { get as httpGet } from 'node:http';
import { get as httpsGet } from 'node:https';

const { CACHE_CHECK_BASE, CACHE_CHECK_SITE: site, CACHE_CHECK_ADMIN_JSON } = process.env;
if (!CACHE_CHECK_BASE || !['site', 'admin', 'docs'].includes(site)) {
  throw new Error('Set CACHE_CHECK_BASE to the origin URL and CACHE_CHECK_SITE to site, admin or docs');
}
const base = new URL(CACHE_CHECK_BASE);
const get = base.protocol === 'https:' ? httpsGet : httpGet;
const revalidate = 'no-cache, no-store, must-revalidate';
const hourly = 'public, max-age=3600';
const immutable = 'public, max-age=31536000, immutable';
const missing = '/origin-cache-check/missing';
const failures = [];
let checks = 0;

function expect(condition, label, detail) {
  checks++;
  if (!condition) failures.push(`${label}: ${detail}`);
}

function request(path, { method = 'GET', headers } = {}) {
  return new Promise((resolve, reject) => {
    const req = get(new URL(path, base), { method, headers, signal: AbortSignal.timeout(10_000) }, (res) => {
      res.setEncoding('utf8');
      let body = '';
      res.on('data', (chunk) => { body += chunk; });
      res.on('error', reject);
      res.on('end', () => resolve({ status: res.statusCode, headers: res.headersDistinct, body }));
    });
    req.on('error', reject);
  });
}

function header(response, path, name, value) {
  const values = response.headers[name] ?? [];
  const expected = value === undefined ? [] : [value];
  expect(values.length === expected.length && values[0] === expected[0],
    path, `${name} expected ${JSON.stringify(expected)}, got ${JSON.stringify(values)}`);
}

async function check(path, cache, { status = 200, type, method, headers } = {}) {
  const response = await request(path, { method, headers });
  const label = headers ? `${path} (${Object.keys(headers).join(', ')})` : path;
  expect(response.status === status, label, `expected HTTP ${status}, got ${response.status}`);
  header(response, label, 'cache-control', cache);
  if (type) {
    const actual = response.headers['content-type']?.[0];
    expect(type.test(actual ?? ''), label, `expected content-type ${type}, got ${actual}`);
  }
  return response;
}

const html = /^text\/html\b/;
const js = /^(?:text|application)\/javascript\b/;
const css = /^text\/css\b/;
const image = /^image\//;
const json = /^application\/json\b/;

async function staticFile(path, cache, type) {
  const response = await check(path, cache, { method: 'HEAD', type });
  header(response, path, 'expires', undefined);
  for (const name of ['etag', 'last-modified']) {
    expect(response.headers[name]?.length === 1 && Boolean(response.headers[name][0]),
      path, `expected a ${name} validator`);
  }
  return response;
}

function assetFromHtml(body, pattern, page = '/') {
  const refs = body.matchAll(/\b(?:src|href)=["']([^"']+)["']/g);
  for (const [, ref] of refs) {
    const url = new URL(ref, base);
    if (url.origin === base.origin && pattern.test(url.pathname)) return url.pathname;
  }
  expect(false, page, `could not find an asset reference matching ${pattern}`);
}

function sameBody(actual, reference, path, referencePath) {
  expect(actual.body === reference.body, path, `expected the same HTML as ${referencePath}`);
}

async function redirect(path, target) {
  const response = await check(path, revalidate, { status: 301 });
  header(response, path, 'location', target);
}

function docsSecurity(response, path, expected) {
  for (const [name, value] of Object.entries({
    'x-frame-options': 'SAMEORIGIN',
    'x-content-type-options': 'nosniff',
    'x-xss-protection': '1; mode=block',
  })) {
    header(response, path, name, expected ? value : undefined);
  }
}

const home = await check('/', revalidate, { type: html });
const index = await check('/index.html', revalidate, { type: html });
sameBody(home, index, '/', '/index.html');

const jsPattern = site === 'docs' ? /^\/_astro\/[^/]+\.[\w-]{8}\.js$/ : /^\/main-[A-Z2-7]{8}\.js$/;
const cssPattern = site === 'docs' ? /^\/_astro\/[^/]+\.[\w-]{8}\.css$/ : /^\/styles-[A-Z2-7]{8}\.css$/;
// The static site landing keeps its small script inline. Exercise the Angular
// shell's hashed assets (including the revalidation checks) from the app entry.
const appHtml = site === 'site' ? (await request('/index.csr.html')).body : home.body;
const jsPath = assetFromHtml(appHtml, jsPattern);
const cssPath = assetFromHtml(appHtml, cssPattern);
if (jsPath) {
  const bundle = await staticFile(jsPath, immutable, js);
  const etag = bundle.headers.etag?.[0];
  if (etag) await check(jsPath, immutable, { status: 304, headers: { 'If-None-Match': etag } });
  if (site === 'docs') docsSecurity(bundle, jsPath, false);
}
if (cssPath) await staticFile(cssPath, immutable, css);
if (site !== 'docs') {
  const chunk = assetFromHtml(appHtml, /^\/chunk-[A-Z2-7]{8}\.js$/);
  if (chunk) await staticFile(chunk, immutable, js);
}

const favicon = await staticFile('/favicon.png', hourly, image);
const lastModified = favicon.headers['last-modified']?.[0];
if (lastModified) {
  await check('/favicon.png', hourly, { status: 304, headers: { 'If-Modified-Since': lastModified } });
}

const fallback = await check(missing, revalidate, { type: html });
const indexEtag = fallback.headers.etag?.[0];
if (indexEtag) await check(missing, revalidate, { status: 304, headers: { 'If-None-Match': indexEtag } });

if (site === 'site') {
  const csr = await check('/index.csr.html', revalidate, { type: html });
  sameBody(fallback, csr, missing, '/index.csr.html');
  sameBody(await check('/login', revalidate, { type: html }), csr, '/login', '/index.csr.html');
  expect(home.body.includes('ng-server-context="ssg"') && !csr.body.includes('ng-server-context="ssg"'),
    '/', 'expected prerendered markup on / and a CSR-only shell on /index.csr.html');
  for (const status of [401, 403, 404, 500, 503]) {
    const path = `/${status}`;
    const error = await check(path, revalidate, { status, type: html });
    sameBody(error, csr, path, '/index.csr.html');
    header(error, path, 'x-robots-tag', 'noindex');
  }
  for (const path of ['/docs', '/docs/', '/documentation', '/documentation/', '/llms.txt', '/llms-full.txt']) {
    const target = path.startsWith('/llms') ? path : '/';
    await redirect(path, `https://docs.domdimabot.com${target}`);
  }
  await staticFile('/og-image.jpg', hourly, image);
  await staticFile('/assets/brand/mark-on-dark.png', hourly, image);
  await staticFile('/assets/i18n/en.json', hourly, json);
  await staticFile('/assets/duel3d/duel_arena.glb', hourly);
  await staticFile('/assets/widget-runtime/unrar.wasm', hourly, /^application\/wasm\b/);
  await staticFile('/overlay-library/v1/badge-bits.webp', hourly, image);
  await staticFile('/robots.txt', hourly, /^text\/plain\b/);
  await staticFile('/sitemap.xml', hourly, /^(?:text|application)\/xml\b/);
} else {
  sameBody(fallback, index, missing, '/index.html');
}

if (site !== 'docs') {
  header(index, '/index.html', 'pragma', 'no-cache');
  header(index, '/index.html', 'expires', '0');
}
if (site === 'admin') {
  sameBody(await check('/channels/cache-check/activity', revalidate, { type: html }),
    index, '/channels/cache-check/activity', '/index.html');
  await staticFile('/assets/brand/mark-on-dark.png', hourly, image);
  // A disposable origin can mount a JSON fixture because the published admin bundle has none.
  if (CACHE_CHECK_ADMIN_JSON) {
    await staticFile(CACHE_CHECK_ADMIN_JSON, hourly, json);
  } else {
    console.log('Admin JSON check skipped. Set CACHE_CHECK_ADMIN_JSON to a fixture path.');
  }
}
if (site === 'docs') {
  const article = await check('/getting-started/', revalidate, { type: html });
  sameBody(article, await check('/getting-started/index.html', revalidate, { type: html }),
    '/getting-started/', '/getting-started/index.html');
  expect(article.body !== index.body, '/getting-started/', 'expected a generated article');
  await check('/404.html', revalidate, { type: html });
  await redirect('/.well-known/llms.txt', 'https://docs.domdimabot.com/llms.txt');
  await staticFile('/llms.txt', hourly, /^text\/plain\b/);
  await staticFile('/pagefind/pagefind.js', hourly, js);
  await staticFile('/pagefind/pagefind-entry.json', hourly, json);
  const manifest = await request('/pagefind/pagefind-entry.json');
  if (json.test(manifest.headers['content-type']?.[0] ?? '')) {
    const hash = JSON.parse(manifest.body).languages.en.hash;
    await staticFile(`/pagefind/pagefind.${hash}.pf_meta`, immutable);
  }
  const codeGuide = '/building-custom-widgets-dima-sdk/';
  const codePage = await check(codeGuide, revalidate, { type: html });
  for (const [extension, type] of [['js', js], ['css', css]]) {
    const codeAsset = assetFromHtml(codePage.body,
      new RegExp(`^/_astro/ec\\.[a-z0-9]{5}\\.${extension}$`), codeGuide);
    if (codeAsset) await staticFile(codeAsset, immutable, type);
  }
  docsSecurity(home, '/', true);
  docsSecurity(fallback, missing, true);
  docsSecurity(favicon, '/favicon.png', false);
}

// Review additions (2026-11-30).
if (site === 'site') {
  const csr = await request('/index.csr.html');
  header(csr, '/index.csr.html', 'pragma', 'no-cache');
  header(csr, '/index.csr.html', 'expires', '0');
  // An unhashed script must never become immutable.
  await staticFile('/assets/widget-runtime/jquery-3.7.1.min.js', hourly, js);
  // OBS browser sources (including matrix-parameter URLs) get the CSR shell, never cached.
  for (const path of ['/overlays/cache-check', '/overlays;mode=obs/duel/1', '/overlays/duel/1', '/pet/cache-check']) {
    sameBody(await check(path, revalidate, { type: html }), csr, path, '/index.csr.html');
  }
}
if (site === 'docs') {
  // Pagefind index/fragment names (pass real ones from the bundle being served).
  for (const path of (process.env.CACHE_CHECK_DOCS_HASHED ?? '').split(',').filter(Boolean)) {
    await staticFile(path, immutable);
  }
  if (!process.env.CACHE_CHECK_DOCS_HASHED) console.log('Pagefind index/fragment check skipped. Set CACHE_CHECK_DOCS_HASHED.');
}
// A range past the end of a hashed file: 416 with at most one Cache-Control header.
if (jsPath) {
  const response = await request(jsPath, { headers: { Range: 'bytes=999999999-' } });
  expect(response.status === 416, `${jsPath} (Range)`, `expected HTTP 416, got ${response.status}`);
  const values = response.headers['cache-control'] ?? [];
  expect(values.length <= 1, `${jsPath} (Range)`, `expected at most one Cache-Control, got ${JSON.stringify(values)}`);
}

// Existing asset locations return a 404 for a missing JS file.
const missingJs = site === 'docs' ? '/_astro/missing.Ab12Cd34.js' : '/chunk-AAAAAAAA.js';
await check(missingJs, revalidate, { status: 404, type: html });
const missingJson = `${missing}.json`;
const soft404 = await check(missingJson, revalidate, { type: html });
sameBody(soft404, fallback, missingJson, missing);

for (const failure of failures) console.error(`FAIL ${failure}`);
console.log(`${site}: ${checks - failures.length}/${checks} assertions passed`);
process.exitCode = failures.length ? 1 : 0;
