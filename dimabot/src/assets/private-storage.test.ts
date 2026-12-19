import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { Readable } from 'node:stream';
import { text } from 'node:stream/consumers';
import { mock, test } from 'node:test';
import { S3Client } from '@aws-sdk/client-s3';

// A real S3Client with a fake transport: every SDK middleware (checksums, signing,
// serialization) runs, so the test sees the exact wire request.
interface Sent { method: string; path: string; headers: Record<string, string>; body: Buffer }
const sent: Sent[] = [];
let reply: (request: Sent) => { statusCode: number; headers?: Record<string, string>; body?: Buffer } = () => ({ statusCode: 200 });
const s3Client = new S3Client({
  region: 'us-east-1', endpoint: 'http://s3.test', forcePathStyle: true, maxAttempts: 1,
  credentials: { accessKeyId: 'test', secretAccessKey: 'test' },
  requestHandler: {
    async handle(request: { method: string; path: string; headers: Record<string, string>; body?: unknown }) {
      let body = Buffer.alloc(0);
      if (request.body && typeof (request.body as Readable).pipe === 'function') {
        const chunks: Buffer[] = [];
        for await (const chunk of request.body as Readable) chunks.push(Buffer.from(chunk));
        body = Buffer.concat(chunks);
      } else if (request.body) body = Buffer.from(request.body as Uint8Array);
      const entry = { method: request.method, path: request.path, headers: request.headers, body };
      sent.push(entry);
      const out = reply(entry);
      return { response: { statusCode: out.statusCode, headers: out.headers ?? {}, body: Readable.from(out.body ? [out.body] : []) } };
    },
  } as never,
});
mock.module('../utils/s3.js', { namedExports: { s3Client, BUCKET: 'bucket' } });
const { assetKey, putPrivateFile, getPrivateFile, deletePrivateFile } = await import('./private-storage.js');

test('assetKey builds owner-scoped keys and refuses path tricks', () => {
  assert.equal(assetKey('533538623', '65a1b2c3d4e5f60718293a4b'), 'private-assets/533538623/65a1b2c3d4e5f60718293a4b');
  for (const [owner, id] of [['..', 'x'], ['a/b', 'x'], ['a', ''], ['a', 'x/../y']]) assert.throws(() => assetKey(owner, id));
});

test('upload streams a plain private body with exact length, no aws-chunked encoding', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'private-storage-'));
  const path = join(directory, 'file.bin');
  const bytes = Buffer.from('private asset bytes '.repeat(1000));
  await writeFile(path, bytes);
  sent.length = 0; reply = () => ({ statusCode: 200 });
  try {
    await putPrivateFile('private-assets/owner/abc', path, bytes.length, 'image/png');
    const [request] = sent;
    const headers = Object.fromEntries(Object.entries(request.headers).map(([k, v]) => [k.toLowerCase(), v]));
    assert.equal(request.method, 'PUT');
    assert.equal(request.path, '/bucket/private-assets/owner/abc');
    assert.equal(headers['x-amz-acl'], 'private');
    assert.equal(headers['cache-control'], 'private, no-store');
    assert.equal(headers['content-type'], 'image/png');
    assert.equal(headers['content-length'], String(bytes.length));
    assert.equal(headers['content-md5'], createHash('md5').update(bytes).digest('base64'));
    assert.equal(headers['x-amz-checksum-sha256'], createHash('sha256').update(bytes).digest('base64'));
    assert.equal(headers['content-encoding'], undefined);
    assert.equal(headers['transfer-encoding'], undefined);
    assert.equal(headers['x-amz-trailer'], undefined);
    assert.equal(headers['x-amz-decoded-content-length'], undefined);
    assert.ok(!String(headers['x-amz-content-sha256'] ?? '').startsWith('STREAMING'));
    assert.deepEqual(request.body, bytes);
    await assert.rejects(putPrivateFile('private-assets/owner/abc', path, bytes.length + 1, 'image/png'), /size changed/);
    reply = () => ({ statusCode: 500, body: Buffer.from('<Error><Code>InternalError</Code></Error>') });
    await assert.rejects(putPrivateFile('private-assets/owner/abc', path, bytes.length, 'image/png'));
  } finally { await rm(directory, { recursive: true, force: true }); }
});

test('reads ask for an explicit range and validate the answer', async () => {
  const object = Buffer.from('0123456789');
  const serve = (request: Sent) => {
    const [, a, b] = /^bytes=(\d+)-(\d+)$/.exec(request.headers.range ?? request.headers.Range)!;
    const body = object.subarray(Number(a), Number(b) + 1);
    return { statusCode: 206, headers: { 'content-length': String(body.length), 'content-range': `bytes ${a}-${b}/${object.length}` }, body };
  };
  sent.length = 0; reply = serve;
  assert.equal(await text(await getPrivateFile('private-assets/o/i', 10)), '0123456789');
  assert.equal(await text(await getPrivateFile('private-assets/o/i', 10, 2, 5)), '234');
  assert.equal(sent[1].headers.range ?? sent[1].headers.Range, 'bytes=2-4');
  // A stored object whose size differs from the metadata is refused before any byte is used.
  await assert.rejects(getPrivateFile('private-assets/o/i', 12, 0, 4), /range mismatch/);
  await assert.rejects(getPrivateFile('private-assets/o/i', 10, 5, 5), /Invalid/);
  await assert.rejects(getPrivateFile('private-assets/o/i', 10, 0, 11), /Invalid/);
  // A store that ignores the range is accepted only when the whole object was wanted.
  reply = () => ({ statusCode: 200, headers: { 'content-length': '10' }, body: object });
  assert.equal(await text(await getPrivateFile('private-assets/o/i', 10)), '0123456789');
  await assert.rejects(getPrivateFile('private-assets/o/i', 10, 0, 5), /length mismatch/);
  // A body shorter than its headers promise errors the stream instead of ending cleanly.
  reply = () => ({ statusCode: 206, headers: { 'content-length': '4', 'content-range': 'bytes 0-3/10' }, body: Buffer.from('012') });
  await assert.rejects(text(await getPrivateFile('private-assets/o/i', 10, 0, 4)), /shorter|length|premature/i);
  reply = () => ({ statusCode: 404, body: Buffer.from('<Error><Code>NoSuchKey</Code></Error>') });
  await assert.rejects(getPrivateFile('private-assets/o/i', 10), /read failed/);
});

test('delete throws when the store does not confirm', async () => {
  reply = () => ({ statusCode: 204 });
  await deletePrivateFile('private-assets/o/i');
  reply = () => ({ statusCode: 500, body: Buffer.from('<Error><Code>InternalError</Code></Error>') });
  await assert.rejects(deletePrivateFile('private-assets/o/i'), /delete failed/);
  await assert.rejects(deletePrivateFile('../other'), /Invalid/);
});
