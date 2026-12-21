// "DomDimaBot vs …" comparison pages: /vs, /vs/<slug> and the Spanish /es/vs, /es/vs/<slug>.
// verify: scripts/saas-ops verify site-<run> --check ops/checks/compare-pages.mjs
//
// Raw HTML (what crawlers and AI fetchers read):
// - Every page is prerendered in its own language: <html lang>, h1, hreflang en/es/x-default, og:locale, X account,
//   a crawlable link to the other language, no untranslated i18n keys, no English row labels on Spanish pages.
// - Competitor pages: an 11-row table with row headers, "not confirmed" text instead of a bare "?", the
//   competitor's official sources, FAQPage data that matches the visible questions and answers, no product data.
// - The hub links to the four competitor pages in its language; the landing footer links to the hub.
// In a browser (phone dark, desktop light):
// - /es/vs/nightbot stays Spanish with stored English, no hydration errors, no sideways scrolling.
// - Phones show each table row as a card with "who" labels; desktop shows the header row instead.
// - FAQ opens with the keyboard; axe finds nothing; the language link, "other comparisons" and breadcrumb links
//   update the URL, language and head (canonical, FAQ data).
import assert from 'node:assert/strict';
import { withBrowser, open, previewUrl, layouts, noOverflow, axe, shot } from './lib/browser-kit.mjs';

assert.equal(process.env.SAAS_TARGET || 'site', 'site', 'this check runs against the site target');

const base = previewUrl().replace(/\/$/, '');
const ORIGIN = 'https://domdimabot.com';
const RIVALS = { nightbot: 'Nightbot', streamelements: 'StreamElements', fossabot: 'Fossabot', 'streamer-bot': 'Streamer.bot' };
const SOURCE_HOSTS = {
  nightbot: /nightbot\.tv/, streamelements: /streamelements\.com/, fossabot: /fossabot\.com/, 'streamer-bot': /streamer\.bot/,
};
const ROWS = 11;
const FAQ = 3;

async function get(path) {
  const response = await fetch(base + path, { redirect: 'follow', headers: { 'User-Agent': 'DomDimaBot-compare-check/1.0' } });
  return { status: response.status, html: await response.text() };
}
const all = (html, re) => [...html.matchAll(re)];
const head = (html) => html.slice(0, html.indexOf('</head>'));
const attr = (tag, name) => tag.match(new RegExp(`${name}="([^"]*)"`))?.[1] ?? null;
const metaContent = (html, key, value) => all(head(html), /<meta\b[^>]*>/g).map((m) => m[0]).filter((tag) => attr(tag, key) === value).map((tag) => attr(tag, 'content'));
const links = (html, rel) => all(head(html), /<link\b[^>]*>/g).map((m) => m[0]).filter((tag) => attr(tag, 'rel') === rel);
const decode = (text) => text.replace(/&amp;/g, '&').replace(/&#39;/g, "'").replace(/&quot;/g, '"').replace(/&lt;/g, '<').replace(/&gt;/g, '>');
const text = (html) => decode(html.replace(/<!--[\s\S]*?-->/g, '').replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim());
const jsonLd = (html) => all(html, /<script[^>]*type="application\/ld\+json"[^>]*>([\s\S]*?)<\/script>/g).map((m) => JSON.parse(m[1]));
const body = (html) => html.slice(html.indexOf('<body'));

// ---------- Raw HTML ----------
for (const lang of ['en', 'es']) {
  const prefix = lang === 'es' ? '/es' : '';
  for (const slug of ['', ...Object.keys(RIVALS)]) {
    const en = `/vs${slug ? `/${slug}` : ''}`;
    const path = prefix + en;
    const label = `${path}:`;
    const { status, html } = await get(path);
    assert.equal(status, 200, `${label} status`);
    assert.ok(!html.includes('id="boot-splash"'), `${label} prerendered`);
    assert.match(html, new RegExp(`<html[^>]*lang="${lang === 'es' ? 'es-MX' : 'en'}"`), `${label} html lang`);
    const hreflang = Object.fromEntries(links(html, 'alternate').filter((tag) => attr(tag, 'hreflang')).map((tag) => [attr(tag, 'hreflang'), attr(tag, 'href')]));
    assert.deepEqual(hreflang, { en: ORIGIN + en, es: `${ORIGIN}/es${en}`, 'x-default': ORIGIN + en }, `${label} hreflang`);
    assert.deepEqual(metaContent(html, 'property', 'og:locale'), [lang === 'en' ? 'en_US' : 'es_MX'], `${label} og:locale`);
    assert.deepEqual(metaContent(html, 'name', 'twitter:site'), [lang === 'en' ? '@domdimabot' : '@domdimabotes'], `${label} X account`);
    const other = lang === 'en' ? `/es${en}` : en;
    assert.match(html, new RegExp(`<a[^>]*href="${other.replace(/[./]/g, '\\$&')}"[^>]*hreflang="${lang === 'en' ? 'es' : 'en'}"`), `${label} crawlable link to ${other}`);
    const visible = text(body(html).replace(/<script[\s\S]*?<\/script>/g, ''));
    assert.ok(!/\b(compare|pageTitles|landing)\.[a-z][\w-]*\.[a-z]/.test(visible), `${label} no raw i18n keys: ${visible.match(/\b(compare|pageTitles|landing)\.[\w.-]+/)?.[0]}`);
    assert.equal(jsonLd(html).filter((data) => data['@type'] === 'SoftwareApplication').length, 0, `${label} no product data`);
    const page = jsonLd(html).filter((data) => data['@type'] === 'WebPage');
    assert.equal(page.length, 1, `${label} one WebPage`);
    assert.match(page[0].dateModified, /^\d{4}-\d{2}-\d{2}$/, `${label} dateModified`);
    assert.equal(page[0].url, ORIGIN + path, `${label} WebPage url`);
    const h1 = text(html.match(/<h1[\s\S]*?<\/h1>/)?.[0] ?? '');

    if (!slug) {
      assert.match(h1, lang === 'en' ? /compared with other Twitch bots/ : /comparado con otros bots de Twitch/, `${label} hub h1`);
      for (const rival of Object.keys(RIVALS)) {
        assert.match(html, new RegExp(`<a[^>]*href="${prefix}/vs/${rival}"`), `${label} hub links to ${rival}`);
      }
      continue;
    }

    assert.equal(h1, `DomDimaBot vs ${RIVALS[slug]}`, `${label} h1`);
    assert.ok(visible.includes(lang === 'en' ? 'December 8, 2026' : '8 de diciembre de 2026'), `${label} checked date in its language`);
    assert.match(html, /<time[^>]*datetime="\d{4}-\d{2}-\d{2}"[^>]*>\s*(Last updated|Última actualización)/, `${label} visible "last updated" date`);
    assert.ok(visible.includes(lang === 'en' ? `${RIVALS[slug]} is a trademark of its owner` : `${RIVALS[slug]} es una marca`), `${label} trademark note`);
    assert.match(html, /href="mailto:support@domdimabot\.com\?subject=/, `${label} correction email`);
    const table = html.match(/<table[\s\S]*?<\/table>/)?.[0] ?? '';
    const rows = all(table.slice(table.indexOf('<tbody')), /<th[^>]*scope="row"[^>]*>([\s\S]*?)<\/th>/g);
    assert.equal(text(rows[0][1]), lang === 'en' ? 'Text to speech' : 'Texto a voz', `${label} strengths come first`);
    assert.equal(rows.length, ROWS, `${label} table rows`);
    assert.equal(all(table, /<th[^>]*scope="col"/g).length, 3, `${label} column headers`);
    const cells = all(table, /<td[^>]*>([\s\S]*?)<\/td>/g).map((m) => text(m[1]));
    assert.equal(cells.length, ROWS * 2, `${label} two cells per row`);
    assert.ok(cells.every((cell) => cell.length > 8 && !/(?:^|\s)\?$/.test(cell)), `${label} no bare "?" cells`);
    assert.ok(cells.some((cell) => cell.includes(lang === 'en' ? 'Not confirmed on its official pages' : 'No lo pudimos confirmar')),
      `${label} unconfirmed facts are labelled`);
    if (lang === 'es') {
      for (const english of ['How it runs', 'Text to speech', 'Pick DomDimaBot if', 'Other comparisons']) assert.ok(!visible.includes(english), `${label} no English "${english}"`);
    }
    const sources = all(html, /<a\b[^>]*>/g).map((m) => m[0]).filter((tag) => attr(tag, 'target') === '_blank').map((tag) => attr(tag, 'href'));
    assert.ok(sources.filter((url) => SOURCE_HOSTS[slug].test(url)).length >= 3, `${label} at least 3 official sources`);
    assert.ok(!sources.some((url) => /staging/.test(url)), `${label} no staging URLs`);

    const faq = jsonLd(html).filter((data) => data['@type'] === 'FAQPage');
    assert.equal(faq.length, 1, `${label} one FAQPage`);
    const questions = all(html, /<summary[^>]*class="cmp-faq__q"[^>]*>([\s\S]*?)<\/summary>/g).map((m) => decode(m[1].trim()));
    const answers = all(html, /<p[^>]*class="cmp-faq__a"[^>]*>([\s\S]*?)<\/p>/g).map((m) => decode(m[1].trim()));
    assert.equal(questions.length, FAQ, `${label} visible FAQ size`);
    assert.deepEqual(faq[0].mainEntity.map((entry) => entry.name), questions, `${label} FAQ data matches the questions`);
    assert.deepEqual(faq[0].mainEntity.map((entry) => entry.acceptedAnswer.text), answers, `${label} FAQ data matches the answers`);
    assert.match(questions[0], new RegExp(RIVALS[slug].replace('.', '\\.')), `${label} first question names ${RIVALS[slug]}`);
  }
}
for (const [path, hub] of [['/', '/vs'], ['/es', '/es/vs']]) {
  assert.match((await get(path)).html, new RegExp(`<a[^>]*href="${hub.replace(/\//g, '\\/')}"`), `${path} footer links to ${hub}`);
}
// Sitemap: each comparison URL with its exact language alternates.
const sitemap = (await get('/sitemap.xml')).html;
for (const slug of ['', ...Object.keys(RIVALS)]) {
  const en = `${ORIGIN}/vs${slug ? `/${slug}` : ''}`;
  const es = en.replace('/vs', '/es/vs');
  for (const loc of [en, es]) {
    const entry = sitemap.match(new RegExp(`<url>\\s*<loc>${loc.replace(/[./]/g, '\\$&')}</loc>([\\s\\S]*?)</url>`))?.[1] ?? '';
    const alternates = Object.fromEntries(all(entry, /hreflang="([^"]+)" href="([^"]+)"/g).map((m) => [m[1], m[2]]));
    assert.deepEqual(alternates, { en, es, 'x-default': en }, `sitemap alternates of ${loc}`);
  }
}
console.log('raw HTML: 10 comparison pages, tables, sources, FAQ data, sitemap and landing links OK');

// ---------- Browser ----------
const headState = (page) => page.evaluate(() => ({
  lang: document.documentElement.lang,
  path: location.pathname.replace(/\/$/, '') || '/',
  canonical: [...document.querySelectorAll('link[rel="canonical"]')].map((l) => l.href),
  faq: [...document.querySelectorAll('script#ld-faq')].map((s) => JSON.parse(s.textContent).mainEntity[0].name),
  h1: document.querySelector('h1')?.textContent.replace(/\s+/g, ' ').trim(),
  title: document.title,
}));
const hydrationErrors = (view) => view.consoleErrors.filter((line) => /NG05\d\d|hydration/i.test(line));
const settle = (page) => page.waitForTimeout(400);

await withBrowser(async (browser) => {
  const all4 = layouts();
  for (const layout of [all4[0], all4[3], { ...all4[0], width: 320, height: 640, label: 'dark 320px' }]) {
    const label = layout.label;
    const phone = layout.width < 720;
    const view = await open(browser, { ...layout, lang: 'en' });
    await view.goto('/es/vs/nightbot', { waitUntil: 'networkidle' });
    await view.page.waitForTimeout(800);
    let state = await headState(view.page);
    assert.equal(state.lang, 'es-MX', `${label} /es/vs/nightbot stays Spanish`);
    assert.equal(state.h1, 'DomDimaBot vs Nightbot', `${label} h1`);
    assert.deepEqual(state.canonical, [`${ORIGIN}/es/vs/nightbot`], `${label} canonical`);
    assert.match(state.faq[0] ?? '', /alternativa a Nightbot/, `${label} Spanish FAQ data`);
    assert.match(state.title, /comparación/, `${label} Spanish title`);
    assert.deepEqual(hydrationErrors(view), [], `${label} no hydration errors`);
    await noOverflow(view.page, `${label} /es/vs/nightbot`);

    // Table layout: cards with "who" labels on phones, a header row on desktop.
    const who = view.page.locator('.cmp-who').first();
    const header = view.page.locator('.cmp-table thead');
    assert.equal(await who.isVisible(), phone, `${label} "who" labels ${phone ? 'shown' : 'hidden'}`);
    const headerBox = await header.boundingBox();
    assert.equal((headerBox?.width ?? 0) > 20 && (headerBox?.height ?? 0) > 20, !phone, `${label} header row ${phone ? 'visually hidden' : 'shown'}`);
    if (phone) {
      // Cards: the feature name sits above the two answers, not beside them.
      const [th, td] = await Promise.all([view.page.locator('.cmp-table tbody th').first().boundingBox(), view.page.locator('.cmp-table tbody td').first().boundingBox()]);
      assert.ok(td.y >= th.y + th.height - 1, `${label} row stacks on phones`);
    }
    await shot(view.page, `compare-es-nightbot-${layout.theme}-${layout.width}`, { fullPage: true });
    await axe(view.page, { label: `${label} /es/vs/nightbot` });

    // FAQ by keyboard.
    await view.page.locator('summary.cmp-faq__q').first().focus();
    await view.page.keyboard.press('Enter');
    assert.equal(await view.page.locator('details.cmp-faq__item').first().evaluate((d) => d.open), true, `${label} Enter opens an FAQ item`);
    assert.ok(await view.page.locator('.cmp-faq__a').first().isVisible(), `${label} answer visible`);

    // Language link → English page; head and content follow.
    await view.page.getByRole('link', { name: /^ES:/ }).click();
    await view.page.waitForURL((url) => url.pathname === '/vs/nightbot', { timeout: 5000 });
    await settle(view.page);
    state = await headState(view.page);
    assert.equal(state.lang, 'en', `${label} language link → English`);
    assert.deepEqual(state.canonical, [`${ORIGIN}/vs/nightbot`], `${label} canonical after language link`);
    assert.match(state.faq[0] ?? '', /Nightbot alternative/, `${label} English FAQ data`);
    assert.ok(await view.page.getByRole('rowheader', { name: 'How it runs' }).isVisible(), `${label} English table`);

    // Other comparisons → Fossabot; head follows (client navigation, same component).
    await view.page.getByRole('link', { name: 'DomDimaBot vs Fossabot' }).click();
    await view.page.waitForURL((url) => url.pathname === '/vs/fossabot', { timeout: 5000 });
    await settle(view.page);
    assert.ok(await view.page.evaluate(() => scrollY) < 40, `${label} the next comparison opens at its top`);
    state = await headState(view.page);
    assert.equal(state.h1, 'DomDimaBot vs Fossabot', `${label} h1 after other comparison`);
    assert.deepEqual(state.canonical, [`${ORIGIN}/vs/fossabot`], `${label} canonical after other comparison`);
    assert.match(state.faq[0] ?? '', /Fossabot alternative/, `${label} FAQ data after other comparison`);
    assert.match(await view.page.locator('.cmp-sources').innerText(), /fossabot\.com/, `${label} Fossabot sources`);

    // Breadcrumb → hub; hub card → Streamer.bot.
    await view.page.locator('.lf-crumbs a').click();
    await view.page.waitForURL((url) => url.pathname === '/vs', { timeout: 5000 });
    await settle(view.page);
    state = await headState(view.page);
    assert.deepEqual(state.canonical, [`${ORIGIN}/vs`], `${label} hub canonical`);
    assert.deepEqual(state.faq, [], `${label} no FAQ data on the hub`);
    await noOverflow(view.page, `${label} /vs`);
    await shot(view.page, `compare-hub-${layout.theme}-${layout.width}`, { fullPage: true });
    await axe(view.page, { label: `${label} /vs` });
    await view.page.locator('a.cmp-hub__card').filter({ hasText: 'Streamer.bot' }).click();
    await view.page.waitForURL((url) => url.pathname === '/vs/streamer-bot', { timeout: 5000 });
    await settle(view.page);
    assert.equal((await headState(view.page)).h1, 'DomDimaBot vs Streamer.bot', `${label} hub card opens the page`);
    view.assertClean({ label });
    await view.close();

    // The landing footer leads to the hub in the reader's language.
    const landing = await open(browser, { ...layout, lang: 'en', path: '/es' });
    await landing.page.waitForTimeout(800);
    await landing.page.locator('footer').getByRole('link', { name: 'Todas las comparaciones' }).click();
    await landing.page.waitForURL((url) => url.pathname.replace(/\/$/, '') === '/es/vs', { timeout: 5000 });
    await settle(landing.page);
    state = await headState(landing.page);
    assert.equal(state.lang, 'es-MX', `${label} /es footer → Spanish hub`);
    assert.match(state.h1, /comparado con otros bots/, `${label} Spanish hub h1`);
    assert.ok(await landing.page.evaluate(() => scrollY) < 40, `${label} the hub opens at its top, not at the footer's scroll position`);
    landing.assertClean({ label: `${label} landing → hub` });
    await landing.close();

    // An English URL is English even for a visitor who saved Spanish; leaving it shows their Spanish again.
    const saved = await open(browser, { ...layout, lang: 'es', path: '/vs/streamelements' });
    await saved.page.waitForTimeout(800);
    state = await headState(saved.page);
    assert.equal(state.lang, 'en', `${label} /vs/streamelements English with saved Spanish`);
    assert.match(state.faq[0] ?? '', /StreamElements alternative/, `${label} English FAQ data with saved Spanish`);
    assert.deepEqual(hydrationErrors(saved), [], `${label} no hydration errors with saved Spanish`);
    await saved.page.locator('.lf-footer').getByRole('link', { name: 'Accessibility' }).click();
    await saved.page.waitForURL((url) => url.pathname.startsWith('/accessibility'), { timeout: 5000 });
    await settle(saved.page);
    state = await headState(saved.page);
    assert.equal(state.lang, 'es-MX', `${label} leaving /vs shows the saved Spanish again`);
    assert.deepEqual(state.faq, [], `${label} no comparison FAQ data on /accessibility`);
    await saved.page.goBack();
    await saved.page.waitForURL((url) => url.pathname === '/vs/streamelements', { timeout: 5000 });
    await settle(saved.page);
    state = await headState(saved.page);
    assert.equal(state.lang, 'en', `${label} Back to /vs/streamelements → English`);
    assert.deepEqual(state.canonical, [`${ORIGIN}/vs/streamelements`], `${label} canonical after Back`);
    saved.assertClean({ label: `${label} saved Spanish` });
    await saved.close();

    // A mistyped comparison URL ends on the 404 page in the visitor's own language, and the next page too.
    for (const [path, stored, expected] of [['/vs/streamlabs', 'es', 'es-MX'], ['/es/vs/typo', 'en', 'en']]) {
      const typo = await open(browser, { ...layout, lang: stored, path });
      await typo.page.waitForTimeout(1000);
      assert.equal((await headState(typo.page)).lang, expected, `${label} ${path} → 404 in the saved language`);
      await typo.page.evaluate(() => { history.pushState({}, '', '/accessibility'); dispatchEvent(new PopStateEvent('popstate', { state: {} })); });
      await typo.page.waitForTimeout(600);
      state = await headState(typo.page);
      assert.equal(state.path, '/accessibility', `${label} reached /accessibility after ${path}`);
      assert.equal(state.lang, expected, `${label} no language left pinned by ${path}`);
      await typo.close();
    }
    console.log(`browser ${label}: language, table layout, FAQ keyboard, axe and links OK`);
  }
});
console.log('compare-pages: all checks passed');
