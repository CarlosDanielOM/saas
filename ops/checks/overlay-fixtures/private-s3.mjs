// Disposable path-style S3 endpoint shared by the API and its behavior check.
import { createServer } from 'node:http';
import assert from 'node:assert/strict';
assert.equal(process.env.S3_ENDPOINT_URL, 'http://127.0.0.1:9311');
export const objects = new Map(), faults = new Set();
const server = createServer(async (req, res) => {
  const key = new URL(req.url, 'http://s3').pathname.replace(/^\/fixture-bucket\//, '');
  const fail = (status, code) => { res.writeHead(status, { 'Content-Type': 'application/xml' }); res.end(`<Error><Code>${code}</Code></Error>`); };
  if (!req.headers.authorization && !faults.has('public')) return fail(403, 'AccessDenied');
  if (faults.has(req.method)) return fail(400, 'BadRequest');
  if (req.method === 'PUT') {
    assert.equal(req.headers['x-amz-acl'], 'private');
    assert.match(req.headers['cache-control'], /private.*no-store/);
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const bytes = Buffer.concat(chunks);
    assert.equal(bytes.length, Number(req.headers['content-length']));
    objects.set(key, bytes);
    return res.end();
  }
  if (req.method === 'DELETE') { objects.delete(key); res.writeHead(204); return res.end(); }
  if (req.method !== 'GET') return fail(405, 'MethodNotAllowed');
  let body = objects.get(key);
  if (!body) return fail(404, 'NoSuchKey');
  if (faults.has('corrupt')) body = Buffer.alloc(body.length);
  if (req.headers.range && !faults.has('ignoreRange')) {
    const [, start, end] = /^bytes=(\d+)-(\d+)$/.exec(req.headers.range);
    res.statusCode = 206;
    res.setHeader('Content-Range', `bytes ${start}-${end}/${body.length}`);
    body = body.subarray(+start, +end + 1);
  }
  res.setHeader('Content-Length', body.length);
  res.end(body);
});
await new Promise(resolve => server.listen(9311, '127.0.0.1', resolve));
server.unref();
