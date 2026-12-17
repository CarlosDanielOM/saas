import express, { type Request, type Response } from 'express';
import { fileURLToPath } from 'node:url';
import { twitchExtensionAuth, type TwitchExtensionRequest } from './middleware/twitch-extension-auth.js';

// Temporary Local Test only. No raw messages, IDs, secrets, URLs or free-form strings
// in the trace, even if a client tries to supply them. No public log-reading route.
const events = new Set([
  'boot', 'environment', 'helper', 'authorized', 'identity', 'features', 'context', 'visibility',
  'focus', 'blur', 'hidden', 'visible', 'pagehide', 'pageshow', 'online', 'offline', 'resize',
  'share.tap', 'share.called', 'share.granted', 'share.unchanged', 'share.silent', 'share.throw',
  'catalog.tap', 'catalog.called', 'catalog.result', 'catalog.error', 'catalog.silent',
  'bits.tap', 'bits.called', 'bits.cancel', 'bits.complete', 'bits.silent', 'bits.throw',
  'sdk.error', 'script.error', 'rejection', 'csp', 'blocked', 'ready', 'items', 'overlay',
  'host.bootstrap', 'host.auth', 'host.identity', 'host.bits', 'host.products', 'host.error',
  'host.transaction', 'host.reload', 'host.visibility', 'host.other', 'host.timeout',
  'receipt.pending', 'receipt.result', 'receipt.error', 'receipt.ignored', 'receipt.storage',
]);
const flags = new Set([
  'mobile','supervisor','twitchParent','hostMobile','android','ios','webview','embedded','secure','visible','focused','online','cookies',
  'madeGood','blocked','queued','parent','self','native','encoded','panel','viewer','storage','helper','share','bits','catalog','cancel','complete','enabled','linked','signedIn',
  'sameViewer','sameChannel','identityChanged','tokenChanged','serverLinked','viewerId','opaque',
  'trusted','active','everActive','pointer','connected','available','development','devReported','currency',
  'matched','didConfirm','didUseBits','receipt','own','shared','repeated','persisted','success',
  'pending','test','dark','script','auth','error','timeout','network','denied','unsupported',
]);
const limits: Record<string,number> = {
  width: 10000, height: 10000, chrome: 999, os: 999, touch: 50, status: 599, count: 1000,
  amount: 10000, delay: 3600000, attempt: 1000, version: 10000, role: 4, phase: 10,
};
function clean(input: unknown) {
  if (!input || typeof input !== 'object' || Array.isArray(input)) return;
  const { event, ms, seq, info } = input as Record<string, unknown>;
  if (typeof event !== 'string' || !events.has(event) ||
      typeof ms !== 'number' || !Number.isInteger(ms) || ms < 0 || ms > 86_400_000 ||
      typeof seq !== 'number' || !Number.isInteger(seq) || seq < 1 || seq > 10000 ||
      !info || typeof info !== 'object' || Array.isArray(info)) return;
  const fields: Record<string,boolean|number> = {};
  for (const [key, value] of Object.entries(info)) {
    if (flags.has(key) && typeof value === 'boolean') fields[key] = value;
    else if (Object.hasOwn(limits, key) && typeof value === 'number' && Number.isInteger(value) && value >= 0 && value <= limits[key]!) fields[key] = value;
    else return;
  }
  return { seq, ms, event, info: fields };
}

const root = fileURLToPath(new URL('../diagnostic/', import.meta.url));
export function installDiagnostic(app: express.Express) {
  const channel = process.env.DIMAFX_DIAGNOSTIC_CHANNEL_ID?.trim();
  if (!channel || !/^\d+$/.test(channel)) {
    app.post('/v1/diagnostic', (_req,res) => res.sendStatus(404));
    return;
  }
  const serve = (res: Response, file: string) => {
    res.set('Cache-Control', 'no-store').set('X-Content-Type-Options', 'nosniff')
      .set('Referrer-Policy', 'no-referrer')
      .set('Content-Security-Policy', "default-src 'none'; script-src 'self' https://extension-files.twitch.tv; style-src 'self'; connect-src 'self' https://api.twitch.tv wss://pubsub-edge.twitch.tv; frame-ancestors https://twitch.tv https://*.twitch.tv https://*.ext-twitch.tv https://*.twitch.tech; base-uri 'none'; form-action 'none'");
    return res.sendFile(file, { root, cacheControl: false });
  };
  app.get(['/mobile.html','/panel.html'], (req, res, next) => {
    if (typeof req.query.state !== 'string' || req.query.state.toLowerCase() !== 'testing') return next();
    return serve(res, 'index.html');
  });
  for (const file of ['style.css','view.js','probe.js']) {
    app.get('/diagnostic/' + file, (_req, res) => serve(res, file));
  }
  let reset = 0, total = 0;
  const counts = new Map<string, number>();
  const parse = express.json({ limit: '8kb', inflate: false });
  app.post('/v1/diagnostic', twitchExtensionAuth, (req: TwitchExtensionRequest, res: Response) => {
    const viewer = req.extension;
    if (!viewer || viewer.channelID !== channel || !viewer.opaqueUserID?.startsWith('U')) return res.sendStatus(403);
    const now = Date.now();
    if (now >= reset) { counts.clear(); total = 0; reset = now + 60000; }
    const count = counts.get(viewer.opaqueUserID) || 0;
    if (count >= 90 || total >= 300) return res.sendStatus(429);
    counts.set(viewer.opaqueUserID, count + 1);
    total++;
    parse(req as Request, res, err => {
      if (err) return res.sendStatus(400);
      const { run, batch } = req.body || {};
      if (typeof run !== 'string' || !/^[a-f0-9]{12}$/.test(run) || !Array.isArray(batch) ||
          batch.length < 1 || batch.length > 12) return res.sendStatus(400);
      const trace = batch.map(clean);
      if (trace.some(row => !row)) return res.sendStatus(400);
      console.log('DimaFX diagnostic D1', JSON.stringify({
        at: new Date().toISOString(), run, linked: viewer.identityShared,
        broadcaster: viewer.role === 'broadcaster', trace,
      }));
      return res.status(204).end();
    });
  });
}
