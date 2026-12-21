// Runs only inside a disposable candidate with an empty, temporary DATA_DIR.
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
const health = await fetch('http://127.0.0.1/api/health');
assert.equal(health.status, 200);
assert.match(health.headers.get('content-type'), /json/);
const page = await fetch('http://127.0.0.1/');
assert.equal(page.status, 200);
const html = await page.text();
assert.match(html, /<html/i);
const png = html.match(/rel="icon"[^>]*href="(\/favicon\.png[^"]*)"/)?.[1];
assert.match(png, /[?&]v=.+/, 'versioned PNG bypasses the immutable cache');
for (const [file, type, signature] of [
  [png, 'image/png', '89504e470d0a1a0a'],
  ['/favicon.ico', 'image/x-icon', '00000100'],
]) {
  const icon = await fetch('http://127.0.0.1' + file);
  assert.equal(icon.status, 200);
  assert.equal(icon.headers.get('content-type'), type);
  const bytes = Buffer.from(await icon.arrayBuffer());
  const expected = file === png
    ? '05e905ca993526020f82f7a5ef2508379dcaba8c256e3078036b1a7e5963411a'
    : 'e7c6627dfa381bc459af9b75225fb06e0654a28bd32bd0d97b985303f2bd2e6b';
  assert.equal(createHash('sha256').update(bytes).digest('hex'), expected, file);
  assert.equal(bytes.subarray(0, signature.length / 2).toString('hex'), signature);
}
console.log('dimadb: API health, built frontend and favicon formats passed.');
