// SEO + AEO: what crawlers and AI assistants get from dimasite.
// verify: scripts/saas-ops verify site-<run> --check ops/checks/seo-site.mjs
//
// Raw HTML (no JavaScript, like most crawlers and AI fetchers):
// - Every prerendered public page (/, /es, /accessibility, /download, /vs…, /es/vs…) is complete HTML with "index, follow",
//   one canonical to its own https://domdimabot.com URL, a matching og:url, its own title and description.
// - / and /es carry hreflang en/es/x-default, the right <html lang>, the landing text in their language, and an
//   FAQ whose FAQPage structured data matches the visible questions one for one.
// - Pages served from the client-only fallback (app, OBS, auth, unknown paths) say noindex and have no canonical.
// - sitemap.xml lists exactly the prerendered pages; robots.txt points to both sitemaps and keeps OBS pages out.
// In a browser (phone, dark; then desktop, light):
// - /es stays Spanish after hydration although the visitor stored English; no hydration errors.
// - The EN/ES button moves between / and /es; the head (canonical, hreflang, FAQ data) follows.
// - FAQ items open and close with the keyboard; client navigation to /accessibility updates canonical/robots,
//   and a client-only page sets noindex with no canonical.
import assert from 'node:assert/strict';
import { withBrowser, open, previewUrl, layouts, noOverflow, axe, shot } from './lib/browser-kit.mjs';

assert.equal(process.env.SAAS_TARGET || 'site', 'site', 'this check runs against the site target');

const base = previewUrl().replace(/\/$/, '');
const ORIGIN = 'https://domdimabot.com';
const COMPARE = ['', '/nightbot', '/streamelements', '/fossabot', '/streamer-bot'].flatMap((page) => [`/vs${page}`, `/es/vs${page}`]);
const PUBLIC = ['/', '/es', '/accessibility', '/download', ...COMPARE];
const CLIENT_ONLY = ['/login', '/overlays/abc123', '/pet/talk', '/someone/dashboard', '/zz-no-such-page-123'];
const FAQ_COUNT = 8;

async function get(path) {
  const response = await fetch(base + path, { redirect: 'follow', headers: { 'User-Agent': 'DomDimaBot-seo-check/1.0' } });
  return { status: response.status, html: await response.text(), url: response.url };
}

const all = (html, re) => [...html.matchAll(re)];
const head = (html) => html.slice(0, html.indexOf('</head>'));
const attr = (tag, name) => tag.match(new RegExp(`${name}="([^"]*)"`))?.[1] ?? null;
const metaContent = (html, key, value) => {
  const tags = all(head(html), /<meta\b[^>]*>/g).map((m) => m[0]).filter((tag) => attr(tag, key) === value);
  return tags.map((tag) => attr(tag, 'content'));
};
const links = (html, rel) => all(head(html), /<link\b[^>]*>/g).map((m) => m[0]).filter((tag) => attr(tag, 'rel') === rel);
const decode = (text) => text.replace(/&amp;/g, '&').replace(/&#39;/g, "'").replace(/&quot;/g, '"').replace(/&lt;/g, '<').replace(/&gt;/g, '>');
const jsonLd = (html) => all(html, /<script[^>]*type="application\/ld\+json"[^>]*>([\s\S]*?)<\/script>/g).map((m) => JSON.parse(m[1]));

// ---------- Raw HTML ----------
const titles = new Map();
for (const path of PUBLIC) {
  const { status, html } = await get(path);
  assert.equal(status, 200, `${path} status`);
  const label = `${path}:`;
  assert.deepEqual(metaContent(html, 'name', 'robots'), ['index, follow'], `${label} one robots meta, index`);
  const canonical = links(html, 'canonical');
  assert.equal(canonical.length, 1, `${label} exactly one canonical`);
  assert.equal(attr(canonical[0], 'href'), ORIGIN + path, `${label} canonical`);
  assert.deepEqual(metaContent(html, 'property', 'og:url'), [ORIGIN + path], `${label} og:url`);
  const title = decode(html.match(/<title>([^<]*)<\/title>/)?.[1] ?? '');
  assert.ok(title.length > 5, `${label} has a title`);
  titles.set(path, title);
  const description = metaContent(html, 'name', 'description');
  assert.equal(description.length, 1, `${label} one description`);
  assert.ok(description[0].length > 50, `${label} description is real`);
  assert.ok(!html.includes('id="boot-splash"'), `${label} prerendered, not the client-only shell`);
  assert.match(html, /<main\b|role="main"/, `${label} has its main content in the HTML`);
  for (const data of jsonLd(html)) assert.ok(data['@context'], `${label} JSON-LD parses`);
  // The product and its prices belong to the landing pages only.
  const app = jsonLd(html).filter((data) => data['@type'] === 'SoftwareApplication').length;
  assert.equal(app, ['/', '/es'].includes(path) ? 1 : 0, `${label} SoftwareApplication only on the landing pages`);
}
assert.equal(new Set(titles.values()).size, PUBLIC.length, `each public page has its own title: ${[...titles.values()]}`);

for (const [path, lang, h1, question] of [['/', 'en', /runs your Twitch chat/, /What is DomDimaBot\?/], ['/es', 'es-MX', /cuida tu chat de Twitch/, /¿Qué es DomDimaBot\?/]]) {
  const { html } = await get(path);
  assert.match(html, new RegExp(`<html[^>]*lang="${lang}"`), `${path} html lang ${lang}`);
  assert.match(html.match(/<h1[\s\S]*?<\/h1>/)?.[0] ?? '', h1, `${path} h1 in its language`);
  const hreflang = Object.fromEntries(links(html, 'alternate').filter((tag) => attr(tag, 'hreflang')).map((tag) => [attr(tag, 'hreflang'), attr(tag, 'href')]));
  assert.deepEqual(hreflang, { en: `${ORIGIN}/`, es: `${ORIGIN}/es`, 'x-default': `${ORIGIN}/` }, `${path} hreflang`);
  assert.deepEqual(metaContent(html, 'property', 'og:locale'), [lang === 'en' ? 'en_US' : 'es_MX'], `${path} og:locale`);
  assert.deepEqual(metaContent(html, 'name', 'twitter:site'), [lang === 'en' ? '@domdimabot' : '@domdimabotes'], `${path} X account for its language`);
  const faq = jsonLd(html).filter((data) => data['@type'] === 'FAQPage');
  assert.equal(faq.length, 1, `${path} one FAQPage`);
  const questions = faq[0].mainEntity.map((entry) => entry.name);
  assert.equal(questions.length, FAQ_COUNT, `${path} FAQ size`);
  assert.match(questions[0], question, `${path} FAQ data in its language`);
  const visible = all(html, /<summary[^>]*class="lf-faq__q"[^>]*>([\s\S]*?)<\/summary>/g).map((m) => decode(m[1].trim()));
  assert.deepEqual(visible, questions, `${path} FAQ data matches the visible questions`);
  const answers = all(html, /<p[^>]*class="lf-faq__a"[^>]*>([\s\S]*?)<\/p>/g).map((m) => decode(m[1].trim()));
  assert.deepEqual(answers, faq[0].mainEntity.map((entry) => entry.acceptedAnswer.text), `${path} FAQ answers match`);
  const types = jsonLd(html).flatMap((data) => data['@graph'] ?? [data]).map((data) => data['@type']);
  for (const type of ['SoftwareApplication', 'Organization', 'WebSite', 'FAQPage']) assert.ok(types.includes(type), `${path} has ${type}`);
  const org = jsonLd(html).flatMap((data) => data['@graph'] ?? [data]).find((data) => data['@type'] === 'Organization');
  for (const url of ['https://x.com/domdimabot', 'https://x.com/domdimabotes']) assert.ok(org.sameAs.includes(url), `${path} Organization sameAs ${url}`);
}
assert.match((await get('/')).html, /<a[^>]*href="\/es"[^>]*hreflang="es"/, '/ links to /es in raw HTML');
assert.match((await get('/es')).html, /<a[^>]*href="\/"[^>]*hreflang="en"/, '/es links to / in raw HTML');
const es = await get('/es');
assert.match(es.html, /Hecho para transmisiones en inglés y español/, '/es description in Spanish');
assert.ok(!/What is DomDimaBot\?/.test(es.html), '/es has no English FAQ');

for (const path of CLIENT_ONLY) {
  const { status, html } = await get(path);
  assert.equal(status, 200, `${path} served by the fallback`);
  assert.deepEqual(metaContent(html, 'name', 'robots'), ['noindex'], `${path} noindex in raw HTML`);
  assert.equal(links(html, 'canonical').length, 0, `${path} has no canonical`);
  assert.deepEqual(jsonLd(html).filter((data) => data['@type'] === 'FAQPage'), [], `${path} has no FAQ data`);
}

const sitemap = (await get('/sitemap.xml')).html;
const locs = all(sitemap, /<loc>([^<]+)<\/loc>/g).map((m) => m[1]);
assert.deepEqual([...locs].sort(), PUBLIC.map((path) => ORIGIN + path).sort(), 'sitemap lists exactly the prerendered pages');
assert.equal(all(sitemap, /hreflang="(en|es|x-default)"/g).length, 3 * (2 + COMPARE.length), 'sitemap hreflang for /, /es and the comparison pages');
const robots = (await get('/robots.txt')).html;
for (const line of ['Sitemap: https://domdimabot.com/sitemap.xml', 'Sitemap: https://docs.domdimabot.com/sitemap-index.xml', 'Disallow: /overlays/', 'Disallow: /pet/', 'Disallow: /mocks']) {
  assert.ok(robots.split('\n').includes(line), `robots.txt has "${line}"`);
}
for (const path of PUBLIC) assert.ok(!robots.split('\n').some((line) => line.trim() === `Disallow: ${path}`), `robots.txt allows ${path}`);
console.log(`raw HTML: ${PUBLIC.length} public pages, ${CLIENT_ONLY.length} client-only pages, sitemap and robots.txt OK`);

// ---------- Browser ----------
const headState = (page) => page.evaluate(() => ({
  lang: document.documentElement.lang,
  robots: [...document.querySelectorAll('meta[name="robots"]')].map((m) => m.content),
  canonical: [...document.querySelectorAll('link[rel="canonical"]')].map((l) => l.href),
  hreflang: [...document.querySelectorAll('link[rel="alternate"][hreflang]')].map((l) => `${l.hreflang}=${l.href}`).sort(),
  faq: [...document.querySelectorAll('script#ld-faq')].map((s) => JSON.parse(s.textContent).mainEntity[0].name),
  h1: document.querySelector('h1')?.textContent.replace(/\s+/g, ' ').trim(),
  path: location.pathname.replace(/\/$/, '') || '/',
}));
const hydrationErrors = (view) => view.consoleErrors.filter((text) => /NG05\d\d|hydration/i.test(text));

await withBrowser(async (browser) => {
  for (const layout of [layouts()[0], layouts()[3]]) {
    const label = layout.label;
    // Stored English must not override the Spanish URL.
    const view = await open(browser, { ...layout, lang: 'en' });
    await view.goto('/es', { waitUntil: 'networkidle' });
    await view.page.waitForTimeout(800);
    let state = await headState(view.page);
    assert.equal(state.lang, 'es-MX', `${label} /es keeps Spanish after hydration`);
    assert.match(state.h1, /cuida tu chat de Twitch/, `${label} /es h1 Spanish`);
    assert.deepEqual(state.robots, ['index, follow'], `${label} /es robots`);
    assert.deepEqual(state.canonical, [`${ORIGIN}/es`], `${label} /es canonical`);
    assert.deepEqual(state.faq, ['¿Qué es DomDimaBot?'], `${label} /es FAQ data Spanish, once`);
    assert.deepEqual(hydrationErrors(view), [], `${label} no hydration errors on /es`);
    await noOverflow(view.page, `${label} /es`);

    // FAQ by keyboard.
    const summary = view.page.locator('summary.lf-faq__q').nth(1); // the first one starts open
    await summary.focus();
    await view.page.keyboard.press('Enter');
    assert.equal(await view.page.locator('#faq details').nth(1).evaluate((d) => d.open), true, `${label} Enter opens an FAQ item`);
    assert.ok(await view.page.locator('.lf-faq__a').nth(1).isVisible(), `${label} answer visible`);
    await shot(view.page, `seo-faq-es-${layout.theme}-${layout.width}`);
    await view.page.keyboard.press('Space');
    assert.equal(await view.page.locator('#faq details').nth(1).evaluate((d) => d.open), false, `${label} Space closes it`);
    await axe(view.page, { include: ['#faq'], label: `${label} FAQ` });

    // Language button moves between the two URLs, and the head follows.
    const openMenu = async () => { if (layout.width < 1080) await view.page.locator('[data-lf="menu"]').click(); };
    await openMenu();
    await view.page.getByRole('link', { name: /^ES:/ }).click();
    await view.page.waitForURL((url) => url.pathname === '/', { timeout: 5000 });
    await view.page.waitForTimeout(300);
    state = await headState(view.page);
    assert.equal(state.lang, 'en', `${label} toggle → English`);
    assert.deepEqual(state.canonical, [`${ORIGIN}/`], `${label} / canonical after toggle`);
    assert.deepEqual(state.faq, ['What is DomDimaBot?'], `${label} FAQ data English after toggle`);
    assert.deepEqual(state.hreflang, [`en=${ORIGIN}/`, `es=${ORIGIN}/es`, `x-default=${ORIGIN}/`], `${label} hreflang after toggle`);
    await openMenu();
    await view.page.getByRole('link', { name: /^EN:/ }).click();
    await view.page.waitForURL((url) => url.pathname.replace(/\/$/, '') === '/es', { timeout: 5000 });
    await view.page.waitForTimeout(300);
    assert.equal((await headState(view.page)).lang, 'es-MX', `${label} toggle back → Spanish`);
    // The logo stays on /es (the document base is /).
    assert.equal(await view.page.locator('a.lf-brand').getAttribute('href'), '/es#home', `${label} logo link on /es`);
    assert.match(await view.page.locator('footer a').filter({ hasText: /Documentación|Docs/ }).first().getAttribute('href'), /docs\.domdimabot\.com\/es\//, `${label} docs links in Spanish on /es`);
    // Back to / after choosing Spanish with the link: the choice is stored, so / stays Spanish.
    await view.page.goBack();
    await view.page.waitForURL((url) => url.pathname === '/', { timeout: 5000 });
    await view.page.waitForTimeout(300);
    assert.equal((await headState(view.page)).lang, 'es-MX', `${label} Back to / keeps the chosen Spanish`);
    await view.page.goForward();
    await view.page.waitForURL((url) => url.pathname.replace(/\/$/, '') === '/es', { timeout: 5000 });
    await view.page.waitForTimeout(300);
    assert.equal((await headState(view.page)).lang, 'es-MX', `${label} Forward to /es → Spanish`);

    // Client navigation to another public page updates the head.
    await view.page.locator('footer a[href="/accessibility"]').click();
    await view.page.waitForURL((url) => url.pathname.startsWith('/accessibility'), { timeout: 5000 });
    await view.page.waitForTimeout(300);
    state = await headState(view.page);
    assert.deepEqual(state.canonical, [`${ORIGIN}/accessibility`], `${label} canonical after client navigation`);
    assert.deepEqual(state.robots, ['index, follow'], `${label} robots after client navigation`);
    assert.deepEqual(state.hreflang, [], `${label} no landing hreflang on /accessibility`);
    assert.deepEqual(state.faq, [], `${label} no FAQ data on /accessibility`);
    assert.equal(await view.page.locator('script#ld-app').count(), 0, `${label} no product data on /accessibility after client navigation`);
    view.assertClean({ label });
    await view.close();

    // Arriving on /es from a search pins Spanish for that URL only: going on to / in the app shows the
    // visitor's own stored language again (English here), as a fresh visit to / would.
    const visit = await open(browser, { ...layout, lang: 'en', path: '/es' });
    await visit.page.waitForTimeout(800);
    assert.equal((await headState(visit.page)).lang, 'es-MX', `${label} search visit to /es is Spanish`);
    await visit.page.evaluate(() => { history.pushState({}, '', '/'); dispatchEvent(new PopStateEvent('popstate', { state: {} })); });
    await visit.page.waitForTimeout(600);
    state = await headState(visit.page);
    assert.equal(state.path, '/', `${label} app navigation reached /`);
    assert.equal(state.lang, 'en', `${label} / after /es → stored English`);
    assert.deepEqual(state.canonical, [`${ORIGIN}/`], `${label} canonical / after /es`);
    visit.assertClean({ label: `${label} /es → /` });
    await visit.close();

    // Reverse Tab from the FAQ (Terra, WCAG 2.4.11): the focused control is never under the sticky header.
    for (const width of [320, 390, 1280]) {
      const narrow = await open(browser, { ...layout, width, path: '/es' });
      await narrow.page.waitForTimeout(800);
      const questions = narrow.page.locator('summary.lf-faq__q');
      for (const index of [0, 3]) {
        // As when tabbing down: the question sits just below the header, the control before it above.
        await questions.nth(index).evaluate((summary) => {
          const header = document.querySelector('.lf-nav').getBoundingClientRect().bottom;
          scrollBy(0, summary.getBoundingClientRect().top - header - 8);
          summary.focus({ preventScroll: true });
        });
        await narrow.page.keyboard.press('Shift+Tab');
        await narrow.page.waitForTimeout(250);
        const cover = await narrow.page.evaluate(() => {
          const header = document.querySelector('.lf-nav').getBoundingClientRect();
          const box = document.activeElement.getBoundingClientRect();
          return { headerBottom: Math.round(header.bottom), top: Math.round(box.top), what: document.activeElement.textContent.trim().slice(0, 30) };
        });
        assert.ok(cover.top >= cover.headerBottom, `${label} ${width}px: "${cover.what}" focused under the sticky header (${cover.top} < ${cover.headerBottom})`);
      }
      await narrow.close();
    }

    // A client-only page stays noindex with no canonical after its scripts run.
    const app = await open(browser, { ...layout, path: '/login' });
    await app.page.waitForTimeout(1200);
    state = await headState(app.page);
    assert.deepEqual(state.robots, ['noindex'], `${label} /login noindex after JS`);
    assert.deepEqual(state.canonical, [], `${label} /login no canonical after JS`);
    app.assertClean({ label: `${label} /login` });
    await app.close();

    // English landing with stored English: unchanged behaviour, English FAQ.
    const en = await open(browser, { ...layout, path: '/' });
    await en.page.waitForTimeout(800);
    state = await headState(en.page);
    assert.equal(state.lang, 'en', `${label} / English`);
    assert.deepEqual(state.faq, ['What is DomDimaBot?'], `${label} / FAQ data`);
    assert.deepEqual(hydrationErrors(en), [], `${label} no hydration errors on /`);
    await en.page.locator('#faq').scrollIntoViewIfNeeded();
    await shot(en.page, `seo-faq-en-${layout.theme}-${layout.width}`);
    en.assertClean({ label: `${label} /` });
    await en.close();
    console.log(`browser ${label}: /es hydration, FAQ keyboard + axe, language URLs, head on client navigation OK`);
  }
});
console.log('seo-site: all checks passed');
