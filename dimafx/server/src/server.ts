import { installReview } from './review.js';
import { installDiagnostic } from './diagnostic.js';
import cors from 'cors';
import { assertProductionConfiguration } from './middleware/twitch-extension-auth.js';
import express from 'express';
import { extensionRouter } from './routes/extension.routes.js';

export function createServer(): express.Express {
  try {
    assertProductionConfiguration();
  } catch (error) {
    // Stay up (health checks pass) but loud: the auth middleware answers every extension request with 503 until fixed.
    console.error(`${String(error)}. Set the missing values and redeploy dimafx-server.`);
  }
  const app = express();

  installReview(app);
  app.use(cors());
  installDiagnostic(app);
  app.use(express.json());

  app.get('/health', (_req, res) => {
    res.status(200).json({ error: false, status: 200, data: { ok: true } });
  });

  app.use('/v1', extensionRouter);

  // Local Test uses the same public host as the API. Forward only the seven packaged
  // assets, with no request credentials, query strings, redirects or user-selected paths.
  for (const file of ['panel.html', 'mobile.html', 'config.html', 'panel.js', 'config.js', 'storefront.css', 'assets/logo-mark-white.png']) {
    app.get('/' + file, async (_req, res) => {
      try {
        const response = await fetch('http://dimafx/' + file, { redirect: 'error', signal: AbortSignal.timeout(3000) });
        if (!response.ok) return res.sendStatus(response.status === 404 ? 404 : 502);
        res.type(file.split('.').at(-1)!).set('Cache-Control', 'no-store').set('X-Content-Type-Options', 'nosniff');
        const policy = response.headers.get('content-security-policy');
        if (policy) res.set('Content-Security-Policy', policy);
        return res.send(Buffer.from(await response.arrayBuffer()));
      } catch {
        return res.sendStatus(502);
      }
    });
  }

  return app;
}
