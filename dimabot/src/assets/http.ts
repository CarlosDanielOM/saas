import type { Request, Response } from 'express';
import { pipeline } from 'node:stream/promises';
import { AssetError, findAsset, readAsset, requireMoodAssetPlan } from './library.js';

export async function serveAsset(req: Request, res: Response, owner: string, id: string, revalidate = false, includeMood = false) {
  const asset = await findAsset(owner, id, includeMood);
  await requireMoodAssetPlan(owner, asset);
  res.setHeader('Cache-Control', 'private, no-store');
  res.setHeader('X-Content-Type-Options', 'nosniff');
  res.setHeader('Referrer-Policy', 'no-referrer');
  res.setHeader('Content-Security-Policy', "default-src 'none'; sandbox");
  res.setHeader('Accept-Ranges', 'bytes');
  res.type(asset.mime);
  // Uploaded bytes are immutable per ID. Revalidate access before reusing bytes;
  // private library previews retain their existing policy.
  if (revalidate) {
    res.setHeader('Cache-Control', 'private, no-cache');
    res.setHeader('ETag', `"asset-${asset.id}"`);
    if (req.fresh) return res.status(304).end();
  }
  let start = 0, end = asset.bytes - 1, partial = false;
  if (req.headers.range) {
    const match = /^bytes=(\d*)-(\d*)$/.exec(req.headers.range);
    if (!match || !match[1] && !match[2]) { res.setHeader('Content-Range', `bytes */${asset.bytes}`); throw new AssetError('invalid_range', 416); }
    if (match[1]) { start = Number(match[1]); if (match[2]) end = Math.min(end, Number(match[2])); }
    else start = Math.max(0, asset.bytes - Number(match[2]));
    if (!Number.isSafeInteger(start) || !Number.isSafeInteger(end) || start > end || start >= asset.bytes) { res.setHeader('Content-Range', `bytes */${asset.bytes}`); throw new AssetError('invalid_range', 416); }
    partial = true;
  }
  // Open storage before any length or range header is set: a failed read then gets a
  // normal error response instead of headers that promise bytes that never come.
  const stream = req.method === 'HEAD' ? undefined : (await readAsset(owner, id, start, end + 1, includeMood)).stream;
  if (partial) res.status(206).setHeader('Content-Range', `bytes ${start}-${end}/${asset.bytes}`);
  res.setHeader('Content-Length', end - start + 1);
  if (!stream) return res.end();
  // A failure after this point aborts the connection, so a client never takes a short body as complete.
  try { await pipeline(stream, res); }
  catch (error) { if (!res.destroyed) throw error; }
}
