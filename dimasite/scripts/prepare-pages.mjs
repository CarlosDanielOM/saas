// Specialize just the two static home pages. All other URLs keep the normal Angular entry.
import assert from 'node:assert/strict';
import { readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { build } from 'esbuild';

const dist = 'dist/dimasite';
const browser = join(dist, 'browser');
const { outputs } = JSON.parse(await readFile(join(dist, 'stats.json'), 'utf8'));
const assets = Object.keys(outputs).filter(name => /^(?:main|chunk)-[A-Z2-7]{8}\.js$/.test(name));

function entry(suffix) {
  const matches = assets.filter(name => outputs[name].entryPoint?.endsWith(suffix));
  assert.equal(matches.length, 1, `Expected one browser entry for ${suffix}, got ${matches}`);
  return matches[0];
}

// Angular preloads only the first few static imports. Discover the rest from the
// compiler's module graph rather than matching minified names or preloading lazy features.
function dependencies(root, exclude = new Set()) {
  const files = new Set();
  function visit(name) {
    if (files.has(name) || exclude.has(name)) return;
    assert(assets.includes(name), `Missing static module ${name}`);
    files.add(name);
    for (const dep of outputs[name].imports) {
      if (dep.kind === 'import-statement' && !dep.external) visit(dep.path);
    }
  }
  visit(root);
  return files;
}

const main = entry('src/main.ts');
const shell = dependencies(main);
const layout = dependencies(entry('/layout/authenticated-layout.component.ts'), shell);
const shared = new Set([...shell, ...layout]);
const routes = {
  commands: '/commands/commands-page.component.ts',
  dashboard: '/dashboard/dashboard.component.ts',
  modules: '/modules/modules-page.component.ts'
};
const manifest = Object.fromEntries(Object.entries(routes).map(([route, suffix]) =>
  [route, [...dependencies(entry(suffix), shared)].map(file => '/' + file)]
));

manifest.layout = [...layout].map(file => '/' + file);

function replaceOnce(html, pattern, replacement) {
  const result = html.replace(pattern, () => replacement);
  assert.notEqual(result, html, `Expected Angular output matching ${pattern}`);
  return result;
}

const csr = join(browser, 'index.csr.html');
const html = await readFile(csr, 'utf8');
const preloads = [...shell].filter(name => name !== main && !html.includes(`href="${name}"`))
  .map(name => `<link rel="modulepreload" href="${name}">`).join('');
await writeFile(csr, replaceOnce(html, '</head>',
  `${preloads}<script>window.__DIMA_ROUTE_CHUNKS__=${JSON.stringify(manifest)}</script></head>`));

// Reuse Angular's lazy analytics chunk. Fail the build if a new static dependency
// inadvertently pulls the framework or the dictionary into the landing script.
const posthog = entry('/posthog-js/dist/module.js');
const result = await build({
  entryPoints: ['src/landing.ts'], bundle: true, minify: true, write: false,
  target: 'es2022', format: 'esm', splitting: true, metafile: true,
  outdir: browser, chunkNames: 'chunk-[hash]', supported: { 'inline-script': false },
  external: ['/' + main],
  define: {
    ANGULAR_ENTRY: JSON.stringify('/' + main),
    // Arrays in esbuild's define table create a shared module, adding a blocking request.
    ANGULAR_PRELOADS: JSON.stringify([...shell].filter(name => name !== main).map(name => '/' + name).join(' '))
  },
  plugins: [{
    name: 'shared-analytics',
    setup(builder) {
      builder.onResolve({ filter: /^posthog-js$/ }, () => ({ path: '/' + posthog, external: true }));
    }
  }]
});
const entryPath = join(browser, 'landing.js');
const imports = result.metafile.outputs[entryPath].imports;
assert(imports.every(dep => dep.kind === 'dynamic-import'), 'Landing entry must work without fetching modules');
const landing = result.outputFiles.find(file => file.path.endsWith('/landing.js'));
for (const file of result.outputFiles) {
  if (file !== landing) await writeFile(file.path, file.contents, { flag: 'wx' });
}
const script = landing.text;
assert(Buffer.byteLength(script) < 14_000 && !/<\/script/i.test(script), 'Invalid landing script');
// The landing already includes critical CSS. Replace that subset with the full
// stylesheet once, avoiding a second style/layout pass during first interaction.
// All other pages can keep using the normal shared, cacheable asset.
const cssName = html.match(/<link rel="stylesheet" href="(styles-[A-Z2-7]{8}\.css)"/)?.[1];
assert(cssName, 'Missing global stylesheet');
const css = await readFile(join(browser, cssName), 'utf8');
assert(!/<\/style/i.test(css), 'Cannot inline global CSS');
for (const file of ['index.html', 'es/index.html']) {
  const path = join(browser, file);
  const input = await readFile(path, 'utf8');
  assert(input.includes('<app-landing-page'), `${file} must be prerendered`);
  // The full Angular fallback starts its own replay queue. On a static page
  // Angular never drains that queue, so don't install its body click listener.
  let page = replaceOnce(input, /<script>window\.__jsaction_bootstrap\([^<]+<\/script>/, '');
  page = page.replace(/<link rel="modulepreload" href="chunk-[A-Z2-7]{8}\.js">/g, '');
  assert(!page.includes('rel="modulepreload"'), 'Unexpected module preload on the landing page');
  page = replaceOnce(page, `<script src="${main}" type="module"></script>`,
    `<script type="module" id="landing-entry">${script}</script>`);
  const globalStyles = /<style>@layer properties;[\s\S]*?<\/style><link rel="stylesheet" href="(styles-[A-Z2-7]{8}\.css)" media="print"[^>]*><noscript><link rel="stylesheet" href="\1"><\/noscript>/;
  assert.equal(page.match(globalStyles)?.[1], cssName, 'Unexpected critical CSS output');
  page = replaceOnce(page, globalStyles, '<style>' + css + '</style>');
  await writeFile(path, page);
}
