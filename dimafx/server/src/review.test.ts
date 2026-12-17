import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createHash, randomBytes } from 'node:crypto';
import type { AddressInfo } from 'node:net';
import { createServer } from './server.js';

const key = randomBytes(32).toString('hex');
const digest = createHash('sha256').update(key).digest('hex');
const origin = 'https://dimafx.domdimabot.com';
async function withReview(hash: string, expires: number, run: (base: string) => Promise<void>) {
  process.env.DIMAFX_REVIEW_SHA256 = hash;
  process.env.DIMAFX_REVIEW_UNTIL_MS = String(expires);
  const server = createServer().listen(0, '127.0.0.1');
  await new Promise<void>(resolve => server.once('listening', resolve));
  try {
    await run('http://127.0.0.1:' + (server.address() as AddressInfo).port + '/review/');
  } finally {
    server.close();
    delete process.env.DIMAFX_REVIEW_SHA256;
    delete process.env.DIMAFX_REVIEW_UNTIL_MS;
  }
}
const exchange = (base: string, body: string, from = origin) =>
  fetch(base + 'exchange', { method: 'POST', headers: { origin: from }, body });

test('absent, invalid and expired invitations fail closed', async () => {
  for (const [hash, until] of [['', Date.now()+60000], ['invalid', Date.now()+60000], [digest, Date.now()-1], [digest, Date.now()+33*86400_000]] as const) {
    await withReview(hash, until, async base => {
      assert.equal((await fetch(base+'portal')).status, 404);
      assert.equal((await exchange(base,key)).status, 404);
    });
  }
});
test('isolated reviewer access, revocation and no production privileges', async () => {
  await withReview(digest, Date.now()+86400000, async base => {
    const landing = await fetch(base);
    assert.equal(landing.status, 200);
    const markup = await landing.text();
    assert.ok(!markup.includes(key) && !markup.includes(digest));
    assert.match(markup,/entry-script/);
    for (const path of ['session','portal','style','script']) {
      assert.equal((await fetch(base+path)).status,401);
    }
    assert.equal((await exchange(base,key,'https://other.invalid')).status,403);
    assert.equal((await exchange(base,digest)).status,403);
    assert.equal((await exchange(base,'x'.repeat(4096))).status,403);
    const accepted = await exchange(base,key);
    assert.equal(accepted.status,204);
    const header = accepted.headers.get('set-cookie')!;
    for(const attr of ['Secure','SameSite=Strict','HttpOnly','Path=/review/','Max-Age=7200']) assert.ok(header.includes(attr));
    const cookie = header.split(';')[0]!;
    assert.equal((await fetch(base+'session',{headers:{cookie:cookie+'0'}})).status,401);
    const second = (await exchange(base,key)).headers.get('set-cookie')!.split(';')[0]!;
    assert.notEqual(cookie,second);
    for(const [path,type] of [['portal','text/html'],['style','text/css'],['script','javascript']] as const){
      const response = await fetch(base+path,{headers:{cookie}});
      assert.equal(response.status,200);
      assert.ok(response.headers.get('content-type')?.includes(type));
      assert.equal(response.headers.get('access-control-allow-origin'),null);
      assert.match(response.headers.get('cache-control')!,/no-store/);
      assert.match(response.headers.get('content-security-policy')!,/frame-ancestors 'none'/);
      assert.equal(response.headers.get('referrer-policy'),'no-referrer');
      assert.ok((await response.text()).length>100);
    }
    assert.equal((await fetch(new URL('/v1/me',base),{headers:{cookie}})).status,401);
    assert.equal((await fetch(base+'logout',{method:'POST',headers:{cookie,origin:'https://other.invalid'}})).status,403);
    assert.equal((await fetch(base+'logout',{method:'POST',headers:{cookie,origin}})).status,204);
    assert.equal((await fetch(base+'session',{headers:{cookie}})).status,401);
    assert.equal((await fetch(base+'session',{headers:{cookie:second}})).status,204);
    for (let i=0;i<120;i++) await exchange(base,'invalid');
    assert.equal((await exchange(base,'bad')).status,429);
    assert.equal((await exchange(base,key)).status,204);
  });
});

test('session replacement invalidates the old cookie and expiry is capped by the invitation', async t => {
  const start = Date.now();
  await withReview(digest, start+60000, async base => {
    const first = await exchange(base,key);
    const cookie = first.headers.get('set-cookie')!.split(';')[0]!;
    const renewed = await fetch(base+'exchange',{method:'POST', headers:{cookie,origin},body:key});
    const header = renewed.headers.get('set-cookie')!;
    const next = header.split(';')[0]!;
    assert.notEqual(cookie,next);
    assert.ok(Number(header.match(/Max-Age=(\d+)/)?.[1]) <= 60);
    assert.equal((await fetch(base+'session',{headers:{cookie}})).status,401);
    assert.equal((await fetch(base+'session',{headers:{cookie:next}})).status,204);
    t.mock.method(Date,'now',()=>start+61000);
    assert.equal((await fetch(base+'portal',{headers:{cookie:next}})).status,404);
    assert.equal((await fetch(base+'session',{headers:{cookie:next}})).status,404);
  });
});
