// SEO + AEO on the docs: structured data, titles, link previews and hreflang that search engines and AI assistants read.
// verify: scripts/saas-ops verify docs-<run> --check ops/checks/seo-docs.mjs   (run ops/checks/docs_llms.py too)
//
// - Every page in the sitemap has one JSON-LD block that parses: Organization (same @id as domdimabot.com), the docs
//   WebSite, and a TechArticle (guides) or WebPage (the two home pages) whose headline, URL and language match the page.
// - No <title> repeats the site title ("DomDimaBot Docs | DomDimaBot Docs"); titles are unique within each language.
// - og:image / twitter:image are set once; hreflang has en and x-default (the English page).
import assert from 'node:assert/strict';

const base = (process.env.SAAS_PREVIEW_URL || '').replace(/\/$/, '');
assert.ok(base, 'SAAS_PREVIEW_URL is required');
const ORIGIN = 'https://docs.domdimabot.com';
const ORG = 'https://domdimabot.com/#organization';

async function get(path) {
  const response = await fetch(base + path, { headers: { 'User-Agent': 'DomDimaBot-docs-check/1.0' } });
  assert.equal(response.status, 200, `${path} status`);
  return response.text();
}
const attr = (tag, name) => tag.match(new RegExp(`${name}="([^"]*)"`))?.[1] ?? null;
const decode = (text) => text.replace(/&amp;/g, '&').replace(/&#39;/g, "'").replace(/&quot;/g, '"').replace(/&lt;/g, '<').replace(/&gt;/g, '>');

const index = await get('/sitemap-index.xml');
const sitemaps = [...index.matchAll(/<loc>([^<]+)<\/loc>/g)].map((m) => new URL(m[1]).pathname);
const pages = [];
for (const sitemap of sitemaps) pages.push(...[...(await get(sitemap)).matchAll(/<loc>([^<]+)<\/loc>/g)].map((m) => new URL(m[1]).pathname));
assert.ok(pages.length > 50, `sitemap lists the guides (${pages.length})`);

const titles = new Map();
for (const path of pages) {
  const html = await get(path);
  const head = html.slice(0, html.indexOf('</head>'));
  const spanish = path === '/es/' || path.startsWith('/es/');
  const home = path === '/' || path === '/es/';
  const titleTags = [...head.matchAll(/<title>([^<]*)<\/title>/g)].map((m) => decode(m[1]));
  assert.equal(titleTags.length, 1, `${path} one <title>`);
  const [title] = titleTags;
  const parts = title.split(' | ');
  assert.ok(parts.length < 2 || parts[0] !== parts[1], `${path} title repeats itself: ${title}`);
  const key = `${spanish ? 'es' : 'en'} ${title}`;
  assert.ok(!titles.has(key), `${path} title "${title}" also used by ${titles.get(key)}`);
  titles.set(key, path);

  const blocks = [...head.matchAll(/<script type="application\/ld\+json">([\s\S]*?)<\/script>/g)].map((m) => JSON.parse(m[1]));
  assert.equal(blocks.length, 1, `${path} one JSON-LD block`);
  const graph = blocks[0]['@graph'];
  const byType = Object.fromEntries(graph.map((node) => [node['@type'], node]));
  assert.equal(byType.Organization?.['@id'], ORG, `${path} Organization`);
  assert.equal(byType.WebSite?.publisher?.['@id'], ORG, `${path} WebSite publisher`);
  const node = byType[home ? 'WebPage' : 'TechArticle'];
  assert.ok(node, `${path} has ${home ? 'WebPage' : 'TechArticle'}`);
  assert.equal(node.url, ORIGIN + path, `${path} JSON-LD url`);
  assert.equal(node.inLanguage, spanish ? 'es' : 'en', `${path} JSON-LD language`);
  const h1 = decode(html.match(/<h1[^>]*>([\s\S]*?)<\/h1>/)?.[1]?.replace(/<[^>]+>/g, '').trim() ?? '');
  if (!home) assert.equal(node.headline, h1, `${path} headline matches h1`);
  assert.ok(home || node.description, `${path} TechArticle has a description`);

  const metas = [...head.matchAll(/<meta\b[^>]*>/g)].map((m) => m[0]);
  assert.equal(metas.filter((tag) => attr(tag, 'property') === 'og:image').length, 1, `${path} one og:image`);
  assert.equal(metas.filter((tag) => attr(tag, 'name') === 'twitter:image').length, 1, `${path} one twitter:image`);
  assert.deepEqual(metas.filter((tag) => attr(tag, 'name') === 'twitter:site').map((tag) => attr(tag, 'content')), [spanish ? '@domdimabotes' : '@domdimabot'], `${path} X account for its language`);
  assert.ok(byType.Organization.sameAs?.includes('https://x.com/domdimabot') && byType.Organization.sameAs.includes('https://x.com/domdimabotes'), `${path} Organization sameAs X accounts`);
  const hreflang = Object.fromEntries([...head.matchAll(/<link\b[^>]*>/g)].map((m) => m[0])
    .filter((tag) => attr(tag, 'rel') === 'alternate' && attr(tag, 'hreflang')).map((tag) => [attr(tag, 'hreflang'), attr(tag, 'href')]));
  const english = ORIGIN + path.replace(/^\/es(\/|$)/, '/');
  assert.equal(hreflang['x-default'], english, `${path} x-default`);
  assert.equal(hreflang.en, english, `${path} hreflang en`);
}
console.log(`seo-docs: ${pages.length} pages: JSON-LD, unique titles, og:image and hreflang OK`);
