// Security headers of the site and admin origins (security report 2026-11, M7), set in
// dimasite/nginx.conf and admin/nginx.conf. Run it against a disposable nginx container that mounts the
// candidate config and the live bundle read-only, then against the live container's own address after the
// reload (not through Cloudflare: the edge tidies odd paths before nginx sees them). Run
// origin-cache-headers.mjs beside it: that one guards the cache and X-Robots-Tag headers of the same files.
//
//   HEADERS_CHECK_BASE=http://127.0.0.1:18471 HEADERS_CHECK_SITE=site node ops/checks/security-headers.mjs
//   HEADERS_CHECK_BASE=http://<dima-admin address> HEADERS_CHECK_SITE=admin node ops/checks/security-headers.mjs
//
// 1. Every answer (pages, files, redirects, errors) says once: do not guess file types, send only the
//    origin as referrer to other sites, and only this site may put the page in a frame.
// 2. Site only: the pages streamers load in OBS carry no framing rule (another tool may nest them), and
//    nothing that merely looks like one escapes the rule, a query string included. The exception list in
//    nginx must cover exactly the OBS routes of app.routes.ts. Not covered here: a broken #fragment never
//    reaches nginx (the app has to refuse that itself).
// 3. Scripts and styles keep a type browsers accept once guessing is off.
import { readFileSync } from 'node:fs';
import { request as httpRequest } from 'node:http';
import { request as httpsRequest } from 'node:https';

const { HEADERS_CHECK_BASE, HEADERS_CHECK_SITE: site } = process.env;
if (!HEADERS_CHECK_BASE || !['site', 'admin'].includes(site)) {
  throw new Error('Set HEADERS_CHECK_BASE to the origin URL and HEADERS_CHECK_SITE to site or admin');
}
const base = new URL(HEADERS_CHECK_BASE);
const send = base.protocol === 'https:' ? httpsRequest : httpRequest;
const SELF_ONLY = "frame-ancestors 'self'";
const failures = [];
let checks = 0;

function expect(condition, label, detail) {
  checks++;
  if (!condition) failures.push(`${label}: ${detail}`);
}

// `path` goes out exactly as written: new URL() would tidy `..` and odd characters away.
function get(path, { method = 'GET', headers = {} } = {}) {
  return new Promise((resolve, reject) => {
    const req = send({ protocol: base.protocol, hostname: base.hostname, port: base.port, path, method,
      headers: { 'user-agent': 'saas-security-headers-check', ...headers }, signal: AbortSignal.timeout(15_000) }, (res) => {
      res.setEncoding('utf8');
      let body = '';
      res.on('data', (chunk) => { body += chunk; });
      res.on('error', reject);
      res.on('end', () => resolve({ status: res.statusCode, headers: res.headersDistinct, body }));
    });
    req.on('error', reject);
    req.end();
  });
}

function one(response, path, name, value) {
  const values = response.headers[name] ?? [];
  const expected = value === null ? [] : [value];
  expect(values.length === expected.length && values[0] === expected[0], path,
    `${name} expected ${JSON.stringify(expected)}, got ${JSON.stringify(values)}`);
}

async function page(path, { frames = SELF_ONLY, status, method, headers } = {}) {
  const response = await get(path, { method, headers });
  const label = method || headers ? `${method ?? 'GET'} ${path} ${JSON.stringify(headers ?? {})}` : path;
  expect(status ? response.status === status : response.status < 500, label, `expected HTTP ${status ?? 'below 500'}, got ${response.status}`);
  one(response, label, 'x-content-type-options', 'nosniff');
  one(response, label, 'referrer-policy', 'strict-origin-when-cross-origin');
  one(response, label, 'content-security-policy', frames);
  return response;
}

// The other ways nginx answers for one address: no body, part of a file, "not changed", a range past the
// end (nginx builds those headers twice), a method it refuses.
async function everyWay(path, frames = SELF_ONLY) {
  const full = await page(path, { frames, status: 200 });
  await page(path, { frames, status: 200, method: 'HEAD' });
  await page(path, { frames, status: 206, headers: { range: 'bytes=0-9' } });
  await page(path, { frames, status: 416, headers: { range: 'bytes=999999999-' } });
  await page(path, { frames, status: 405, method: 'POST' });
  const etag = full.headers.etag?.[0];
  expect(Boolean(etag), path, 'expected an ETag to ask "not changed" with');
  if (etag) await page(path, { frames, status: 304, headers: { 'if-none-match': etag } });
}

// 1. Every kind of answer.
const home = await page('/', { status: 200 });
await page('/index.html', { status: 200 });
await page('/login', { status: 200 });
await page('/cdom201/dashboard', { status: 200 });
await page('/security-headers-check/missing', { status: 200 });
await page('/security-headers-check/missing.js', { status: 404 });
await page('/favicon.ico', { status: 200 });
for (const path of ['/', '/index.html', '/login', '/favicon.ico']) await everyWay(path);
let app = home;
if (site === 'site') {
  // The landing document inlines its JS and CSS. Test the app's external assets here.
  app = await page('/index.csr.html', { status: 200 });
  for (const code of [401, 403, 404, 500, 503]) await page(`/${code}`, { status: code });
  await page('/docs', { status: 301 });
  await page('/llms.txt', { status: 301 });
  await page('/robots.txt', { status: 200 });
}

// 3. The scripts and styles the page itself loads.
const assets = [...app.body.matchAll(/(?:src|href)="([^"]+\.(?:js|css))"/g)].map((match) => match[1]);
const script = assets.find((path) => path.endsWith('.js'));
const style = assets.find((path) => path.endsWith('.css'));
expect(Boolean(script && style), '/', `expected a script and a stylesheet in the page, found ${JSON.stringify(assets.slice(0, 4))}`);
for (const [path, type] of [[script, /^(?:text|application)\/javascript\b/], [style, /^text\/css\b/]]) {
  if (!path) continue;
  const url = path.startsWith('/') ? path : `/${path}`;
  const response = await page(url, { status: 200 });
  expect(type.test(response.headers['content-type']?.[0] ?? ''), url, `content-type ${response.headers['content-type']} would be refused`);
  await everyWay(url);
}

// Addresses of OBS pages. The admin has none, so there they keep the rule like any other address.
const obs = ['/pet/cap_AbC-123', '/pet/cap_AbC-123/', '/overlays/pub_AbC-123', '/overlays/pub_AbC-123/', '/overlays/duel/533538623',
  '/overlays/duel/533538623/leaderboard', '/overlays/duel/533538623/leaderboard/', '/overlays/widgets/533538623',
  '/overlays/roulette/533538623', '/overlays/chat-sound/533538623'];
if (site === 'admin') for (const path of obs) await page(path, { status: 200 });

// 2. OBS pages.
if (site === 'site') {
  for (const path of obs) await page(path, { frames: null, status: 200 });
  await everyWay('/overlays/pub_AbC-123', null);

  // Close to an OBS address, but the app would show something else (or nginx and the browser could disagree).
  // A query string is refused whole: with a broken one the app falls back to the landing page.
  const notObs = ['/overlays', '/overlays/', '/pet', '/pet/', '/pet/a/b', '/overlays/a/b/c/d', '/overlays/unknown/533538623',
    '/overlays/roulette/1/leaderboard', '/overlays/pub1//', '//overlays/pub1', '/overlays//pub1',
    '/overlays/pub1?', '/overlays/pub1?v=1', '/overlays/pub1?x=%E0%A4%A', '/overlays/pub1/?x=%', '/pet/cap1?a=(b', '/overlays/duel/1?x=/dashboard',
    '/overlays/pub1/../../cdom201/dashboard', '/overlays/pub1%2f..%2f..%2fdashboard', '/overlays/%2e%2e/dashboard', '/overlays/pub1;a=1',
    '/overlays/pub1(aux:dashboard)', '/overlays/pub1%20', '/overlays/pub.1', '/Overlays/pub1', '/x/overlays/pub1', '/cdom201/overlays',
    '/login?next=/overlays/pub1', '/overlays/pub1/%3Fx', '/pet/cap.html', '/overlays/index.html'];
  for (const path of notObs) await page(path);

  // The exception list covers every OBS route of the app (a missing one works in OBS but not inside another page).
  const routes = readFileSync(new URL('../../dimasite/src/app/app.routes.ts', import.meta.url), 'utf8');
  // Every route under pet/ or overlays/, however it is written or wrapped (the streamer pages use 'overlays' and 'pet' alone).
  const obsRoutes = [...routes.matchAll(/path:\s*['"`]((?:pet|overlays)\/[^'"`]+)['"`]/g)].map((match) => match[1]);
  expect(obsRoutes.length >= 7, 'app.routes.ts', `expected at least the 7 OBS routes, found ${obsRoutes.length}`);
  for (const route of obsRoutes) await page(`/${route.replace(/:[A-Za-z]+/g, 'id_1')}`, { frames: null, status: 200 });
}

if (failures.length) {
  console.error(`FAIL ${failures.length} of ${checks} checks (${site}, ${base.origin})`);
  for (const failure of failures) console.error(`  ${failure}`);
  process.exitCode = 1;
} else {
  console.log(`PASS ${checks} checks: security headers on ${site} (${base.origin})`);
}
