import express, { type Response } from 'express';
import { dimabotClient } from '../services/dimabot-client.js';
import { ensureChannelMatches, twitchExtensionAuth, verifyBitsReceipt, type TwitchExtensionRequest, type VerifiedBitsTransaction } from '../middleware/twitch-extension-auth.js';

import { confirmTransaction } from '../services/twitch-transactions.js';

const router = express.Router();

function getParamValue(value: string | string[] | undefined): string {
  return Array.isArray(value) ? value[0] : value || '';
}

function extensionIdentityBody(req: TwitchExtensionRequest): Record<string, unknown> {
  return {
    userID: req.extension?.userID,
    opaqueUserID: req.extension?.opaqueUserID,
    displayName: undefined
  };
}

function proxyResponse<T>(res: Response, payload: { error: boolean; status?: number; message?: string; data?: T; meta?: Record<string, unknown> }): Response {
  return res.status(payload.status || (payload.error ? 500 : 200)).json(payload);
}

router.use(twitchExtensionAuth);
// Anonymous (A-prefixed) JWTs can browse but cannot perform non-Bits mutations.
router.use((req: TwitchExtensionRequest, res: Response, next) => {
  if (['POST', 'PATCH', 'DELETE'].includes(req.method) && req.extension?.opaqueUserID?.startsWith('A') && !req.path.endsWith('/purchase')) {
    res.status(403).json({ error: true, status: 403, message: 'Log in to Twitch to use DimaFX' }); return;
  }
  next();
});

router.get('/channels/:channelID/overlay-status', async (req: TwitchExtensionRequest, res: Response) => {
  const channelID = getParamValue(req.params.channelID);
  if (!ensureChannelMatches(req, res, channelID)) return;
  res.setHeader('Cache-Control', 'no-store');
  const path = `/extensions/dimafx/internal/channels/${encodeURIComponent(channelID)}/overlay-status`;
  try {
    // A logged-in viewer also gets their running cooldowns (meta.cooldowns). The verified IDs travel in the
    // body, never in a URL. Only older APIs missing this route fall back to plain status.
    if (req.extension?.opaqueUserID?.startsWith('U')) {
      const payload = await dimabotClient.post<{ connected: boolean; itemsRev?: string }>(path, {
        userID: req.extension.userID, opaqueUserID: req.extension.opaqueUserID,
      });
      if (payload.status !== 404 && payload.status !== 405) return proxyResponse(res, payload);
    }
    return proxyResponse(res, await dimabotClient.get<{ connected: boolean; itemsRev?: string }>(path));
  } catch {
    return res.status(503).json({ error: true, status: 503, message: 'DimaFX connection status unavailable' });
  }
});

router.get('/me', async (req: TwitchExtensionRequest, res: Response) => {
  try {
    if (!req.extension) {
      return res.status(401).json({ error: true, message: 'Unauthorized', status: 401 });
    }

    if (!req.extension.userID) {
      return res.status(200).json({
        error: false,
        status: 200,
        data: {
          identityShared: false,
          platform: 'twitch',
          opaqueUserID: req.extension.opaqueUserID,
          channelID: req.extension.channelID,
          balance: 0,
          inventory: null
        }
      });
    }

    const payload = await dimabotClient.post<Record<string, unknown>>(
      `/extensions/dimafx/internal/channels/${encodeURIComponent(req.extension.channelID)}/viewers/${encodeURIComponent(req.extension.userID)}/init`,
      {}
    );

    return res.status(payload.status || 200).json({
      ...payload,
      data: {
        identityShared: true,
        platform: 'twitch',
        channelID: req.extension.channelID,
        userID: req.extension.userID,
        inventory: payload.data,
        balance: Number((payload.data as { balance?: number } | undefined)?.balance || 0)
      }
    });
  } catch (error) {
    console.error('Error in GET /v1/me:', { error: error instanceof Error ? error.message : String(error), timestamp: new Date().toISOString() });
    return res.status(500).json({ error: true, message: 'Internal server error', status: 500 });
  }
});

router.get('/channels/:channelID/items', async (req: TwitchExtensionRequest, res: Response) => {
  try {
    const channelID = getParamValue(req.params.channelID);
    if (!ensureChannelMatches(req, res, channelID)) return;

    res.setHeader('Cache-Control', 'no-store');
    const payload = await dimabotClient.get<unknown[]>(`/extensions/dimafx/internal/channels/${encodeURIComponent(channelID)}/items`);
    return proxyResponse(res, payload);
  } catch (error) {
    console.error('Error in GET /v1/channels/:channelID/items:', { channelID: req.params.channelID, error: error instanceof Error ? error.message : String(error), timestamp: new Date().toISOString() });
    return res.status(500).json({ error: true, message: 'Internal server error', status: 500 });
  }
});

router.patch('/channels/:channelID/me/config', async (req: TwitchExtensionRequest, res: Response) => {
  try {
    const channelID = getParamValue(req.params.channelID);
    if (!ensureChannelMatches(req, res, channelID)) return;
    if (!req.extension?.userID) {
      return res.status(403).json({ error: true, message: 'Share your Twitch identity to save DimaFX preferences', status: 403 });
    }

    const payload = await dimabotClient.patch<Record<string, unknown>>(
      `/extensions/dimafx/internal/channels/${encodeURIComponent(channelID)}/viewers/${encodeURIComponent(req.extension.userID)}/config`,
      {
        quickPurchasePriority: req.body?.quickPurchasePriority,
        quickPurchaseAction: req.body?.quickPurchaseAction
      }
    );
    return proxyResponse(res, payload);
  } catch (error) {
    console.error('Error in PATCH /v1/channels/:channelID/me/config:', { channelID: req.params.channelID, error: error instanceof Error ? error.message : String(error), timestamp: new Date().toISOString() });
    return res.status(500).json({ error: true, message: 'Internal server error', status: 500 });
  }
});

router.post('/channels/:channelID/items/:itemID/tts-check', async (req: TwitchExtensionRequest, res: Response) => {
  const channelID = getParamValue(req.params.channelID);
  if (!ensureChannelMatches(req, res, channelID)) return;
  if (!req.extension?.userID || !req.extension.opaqueUserID?.startsWith('U')) return res.status(403).json({ error: true, status: 403, message: 'Share your Twitch identity to submit viewer speech' });
  try {
    const payload = await dimabotClient.post(`/extensions/dimafx/internal/channels/${encodeURIComponent(channelID)}/items/${encodeURIComponent(getParamValue(req.params.itemID))}/tts-check`, { userID: req.extension.userID, ttsText: req.body?.ttsText });
    if (payload.status === 400 && (payload as {code?: string}).code === 'TTS_TOO_LONG') return proxyResponse(res, payload);
    if (payload.error && ![403, 429].includes(payload.status || 0)) return res.status(200).json({ error: false, status: 200, data: { allowed: false, reason: 'unavailable' } });
    return proxyResponse(res, payload);
  } catch { return res.status(200).json({ error: false, status: 200, data: { allowed: false, reason: 'unavailable' } }); }
});

// At most one fixed reason per minute. Never log receipts, JWTs or viewer details.
let nextReceiptWarning = 0;
function receiptWarning(reason: string) {
  if (Date.now() < nextReceiptWarning) return;
  nextReceiptWarning = Date.now() + 60_000;
  console.warn('DimaFX receipt check:', reason);
}

router.post('/channels/:channelID/items/:itemID/purchase', async (req: TwitchExtensionRequest, res: Response) => {
  try {
    const channelID = getParamValue(req.params.channelID);
    const itemID = getParamValue(req.params.itemID);
    if (!ensureChannelMatches(req, res, channelID)) return;

    const hasReceipt = req.body?.transactionReceipt !== undefined;
    let bitsTransaction: VerifiedBitsTransaction | undefined;
    const receipt = hasReceipt ? verifyBitsReceipt(req.body.transactionReceipt, req.extension!, receiptWarning) : null;
    if (hasReceipt && !receipt) {
      return res.status(400).json({ error: true, status: 400, code: 'INVALID_BITS_RECEIPT', message: 'Invalid Twitch Bits receipt' });
    }
    if (receipt) {
      const result = await confirmTransaction(receipt, channelID, receiptWarning);
      if (result === 'pending') {
        return res.status(503).json({ error: true, status: 503, message: 'Twitch confirmation pending. Retry this receipt.' });
      }
      if (result === 'mismatch') {
        return res.status(403).json({ error: true, status: 403, code: 'INVALID_BITS_RECEIPT', message: 'Twitch transaction does not match this channel or product' });
      }
      bitsTransaction = result;
    }
    if (!bitsTransaction && !req.extension?.opaqueUserID?.startsWith('U')) {
      return res.status(403).json({ error: true, status: 403, message: 'Log in to Twitch to use free DimaFX items' });
    }
    const payload = await dimabotClient.post<Record<string, unknown>>(
      `/extensions/dimafx/internal/channels/${encodeURIComponent(channelID)}/items/${encodeURIComponent(itemID)}/purchase`,
      {
        ...extensionIdentityBody(req),
        sku: req.body?.sku,
        // Signed test transactions never fund real wallet balances, even when Twitch reports list cost.
        bitsTransaction: bitsTransaction ? { ...bitsTransaction, verifiedChannelID: channelID,
          amount: bitsTransaction.inDevelopment ? 0 : bitsTransaction.amount } : undefined,
        identityShared: req.extension?.identityShared,
        action: req.body?.action,
        ttsText: req.body?.ttsText
      }
    );
    // Receipt identity allows fulfillment, not access to a private wallet.
    if (!req.extension?.identityShared && payload.data) delete payload.data.inventory;
    return proxyResponse(res, payload);
  } catch (error) {
    console.error('Error in POST /v1/channels/:channelID/items/:itemID/purchase:', { channelID: req.params.channelID, itemID: req.params.itemID, error: error instanceof Error ? error.message : String(error), timestamp: new Date().toISOString() });
    return res.status(500).json({ error: true, message: 'Internal server error', status: 500 });
  }
});

router.post('/channels/:channelID/items/:itemID/use-credit', async (req: TwitchExtensionRequest, res: Response) => {
  try {
    const channelID = getParamValue(req.params.channelID);
    const itemID = getParamValue(req.params.itemID);
    if (!ensureChannelMatches(req, res, channelID)) return;
    if (!req.extension?.userID) {
      return res.status(403).json({ error: true, message: 'Share your Twitch identity to use DimaFX credits', status: 403 });
    }

    const payload = await dimabotClient.post<Record<string, unknown>>(
      `/extensions/dimafx/internal/channels/${encodeURIComponent(channelID)}/items/${encodeURIComponent(itemID)}/use-credit`,
      { ...extensionIdentityBody(req), action: req.body?.action, ttsText: req.body?.ttsText, expectedPrice: req.body?.expectedPrice }
    );
    return proxyResponse(res, payload);
  } catch (error) {
    console.error('Error in POST /v1/channels/:channelID/items/:itemID/use-credit:', { channelID: req.params.channelID, itemID: req.params.itemID, error: error instanceof Error ? error.message : String(error), timestamp: new Date().toISOString() });
    return res.status(500).json({ error: true, message: 'Internal server error', status: 500 });
  }
});

router.post('/channels/:channelID/items/:itemID/redeem', async (req: TwitchExtensionRequest, res: Response) => {
  try {
    const channelID = getParamValue(req.params.channelID);
    const itemID = getParamValue(req.params.itemID);
    if (!ensureChannelMatches(req, res, channelID)) return;
    if (!req.extension?.userID) {
      return res.status(403).json({ error: true, message: 'Share your Twitch identity to redeem saved items', status: 403 });
    }

    const payload = await dimabotClient.post<Record<string, unknown>>(
      `/extensions/dimafx/internal/channels/${encodeURIComponent(channelID)}/items/${encodeURIComponent(itemID)}/redeem`,
      extensionIdentityBody(req)
    );
    return proxyResponse(res, payload);
  } catch (error) {
    console.error('Error in POST /v1/channels/:channelID/items/:itemID/redeem:', { channelID: req.params.channelID, itemID: req.params.itemID, error: error instanceof Error ? error.message : String(error), timestamp: new Date().toISOString() });
    return res.status(500).json({ error: true, message: 'Internal server error', status: 500 });
  }
});

export const extensionRouter = router;
