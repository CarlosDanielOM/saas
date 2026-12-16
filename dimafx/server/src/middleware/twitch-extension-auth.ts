import type { NextFunction, Request, Response } from 'express';
import { createHmac, timingSafeEqual } from 'node:crypto';

export interface TwitchExtensionIdentity {
  channelID: string;
  userID?: string;
  opaqueUserID?: string;
  role?: string;
  token: string;
  identityShared: boolean;
}
export interface TwitchExtensionRequest extends Request { extension?: TwitchExtensionIdentity }
interface TwitchExtensionJwtPayload {
  channel_id?: string; user_id?: string; opaque_user_id?: string; role?: string; exp?: number;
}
export interface VerifiedBitsTransaction {
  transactionID: string; userID: string; sku: string; amount: number; time: string; inDevelopment: boolean;
}

export function assertProductionConfiguration(): void {
  if (process.env.NODE_ENV !== 'production') return;
  const missing = ['TWITCH_EXTENSION_SECRET', 'DIMAFX_SERVICE_TOKEN', 'TWITCH_EXTENSION_CLIENT_ID', 'TWITCH_EXTENSION_CLIENT_SECRET'].filter(name => !process.env[name]?.trim());
  if (process.env.DIMAFX_ALLOW_UNVERIFIED_TWITCH_JWT === 'true') missing.push('DIMAFX_ALLOW_UNVERIFIED_TWITCH_JWT must be disabled');
  if (missing.length) throw new Error(`DimaFX production configuration invalid: ${missing.join(', ')}`);
}

/** Twitch extension secrets are base64 encoded, never literal UTF-8 signing keys. */
function signingSecret(): Buffer { return Buffer.from(process.env.TWITCH_EXTENSION_SECRET || '', 'base64'); }
function decode(token: string): Record<string, unknown> | null {
  try { return JSON.parse(Buffer.from(token.split('.')[1], 'base64url').toString('utf8')); } catch { return null; }
}
/** Receipts have their own replay/age policy below; authentication tokens always require exp. */
export function verifyTwitchJwt(token: string, requireExpiration = true): Record<string, unknown> | null {
  try {
    const parts = token.split('.');
    if (parts.length !== 3 || parts.some(part => !part)) return null;
    if (JSON.parse(Buffer.from(parts[0], 'base64url').toString('utf8')).alg !== 'HS256') return null;
    const key = signingSecret();
    if (!key.length) return null;
    const expected = createHmac('sha256', key).update(`${parts[0]}.${parts[1]}`).digest();
    const actual = Buffer.from(parts[2], 'base64url');
    if (actual.length !== expected.length || !timingSafeEqual(actual, expected)) return null;
    const payload = decode(token);
    if (!payload || (requireExpiration && !validExpiration(payload.exp))) return null;
    return payload;
  } catch { return null; }
}
function validExpiration(exp: unknown): boolean {
  return typeof exp === 'number' && Number.isFinite(exp) && exp * 1000 > Date.now();
}

// The receipt identifies the transaction. The authoritative product and UTC timestamp
// come from the matching Helix record, including during Local and Hosted Test.
export interface SignedBitsReceipt {
  transactionID: string; userID: string; sku?: string; amount?: number; inDevelopment?: boolean;
}

export function recentTransaction(time: number): boolean {
  return Number.isFinite(time) && time <= Date.now() + 300_000 && time >= Date.now() - 30 * 86400_000;
}

export function verifyBitsReceipt(receipt: unknown, identity: TwitchExtensionIdentity,
  rejected?: (reason: string) => void): SignedBitsReceipt | null {
  const fail = (reason: string) => { rejected?.(reason); return null; };
  const payload = typeof receipt === 'string' && verifyTwitchJwt(receipt, false);
  if (!payload) return fail('signature');
  if (payload.topic !== 'bits_transaction_receipt') return fail('topic');
  let raw = payload.data;
  if (typeof raw === 'string') {
    try { raw = JSON.parse(raw); } catch { return fail('data'); }
  }
  if (!raw || typeof raw !== 'object') return fail('data');
  const data = raw as Record<string, unknown>;
  const transactionID = data.transactionId ?? data.transactionID;
  const payer = data.userId ?? data.userID;
  const userID = typeof payer === 'number' && Number.isSafeInteger(payer) && payer > 0 ? String(payer) : payer;
  if (typeof transactionID !== 'string' || !transactionID.trim() || transactionID.length > 256) return fail('transaction');
  if (typeof userID !== 'string' || !userID.trim()) return fail('payer');
  if (identity.userID && identity.userID !== userID) return fail('account');
  // Check recognizable receipt timestamps here as well as the mandatory Helix timestamp.
  const stamp = typeof data.time === 'string' || typeof data.time === 'number' ? String(data.time) : '';
  const time = /^\d{10}$/.test(stamp) ? Number(stamp) * 1000 : /^\d{13}$/.test(stamp) ? Number(stamp) : Date.parse(stamp);
  if (Number.isFinite(time) && !recentTransaction(time)) return fail('age');

  // Never infer that a missing product, cost or development flag means a live payment.
  const product = data.product && typeof data.product === 'object' ? data.product as {
    sku?: unknown; cost?: { type?: unknown; amount?: unknown }; inDevelopment?: unknown
  } : undefined;
  const sku = product?.sku === '' ? undefined : product?.sku ?? undefined;
  if (sku !== undefined && (typeof sku !== 'string' || !sku.trim())) return fail('sku');
  const cost = product?.cost;
  if (cost?.type != null && cost.type !== '' && (typeof cost.type !== 'string' || cost.type.toLowerCase() !== 'bits')) return fail('currency');
  const rawAmount = cost?.amount === '' ? undefined : cost?.amount ?? undefined;
  const amount = typeof rawAmount === 'string' && /^\d+$/.test(rawAmount) ? Number(rawAmount) : rawAmount;
  if (amount !== undefined && (typeof amount !== 'number' || !Number.isSafeInteger(amount) || amount < 0)) return fail('amount');
  const mode = product?.inDevelopment;
  const inDevelopment = mode === true || mode === 'true' ? true : mode === false || mode === 'false' ? false : undefined;
  if (inDevelopment && process.env.DIMAFX_ALLOW_DEVELOPMENT_PRODUCTS !== 'true') return fail('development');
  return { transactionID, userID, sku, amount, inDevelopment };
}

export function twitchExtensionAuth(req: TwitchExtensionRequest, res: Response, next: NextFunction): void {
  try { assertProductionConfiguration(); } catch (error) {
    console.error(String(error));
    res.status(503).json({ error: true, status: 503, message: 'DimaFX production configuration invalid; operator action required' }); return;
  }
  const auth = req.header('authorization');
  const token = auth?.startsWith('Bearer ') ? auth.slice(7) : req.header('x-extension-jwt');
  if (!token) { res.status(401).json({ error: true, message: 'Missing Twitch Extension token', status: 401 }); return; }
  const allowUnverified = process.env.NODE_ENV !== 'production' && process.env.DIMAFX_ALLOW_UNVERIFIED_TWITCH_JWT === 'true';
  const payload = (signingSecret().length ? verifyTwitchJwt(token) : allowUnverified ? decode(token) : null) as TwitchExtensionJwtPayload | null;
  if (!payload || typeof payload.channel_id !== 'string' || !payload.channel_id || !validExpiration(payload.exp) ||
      (payload.user_id !== undefined && typeof payload.user_id !== 'string') ||
      (payload.opaque_user_id !== undefined && typeof payload.opaque_user_id !== 'string')) {
    res.status(401).json({ error: true, message: 'Invalid Twitch Extension token', status: 401 }); return;
  }
  req.extension = { channelID: payload.channel_id, userID: payload.user_id, opaqueUserID: payload.opaque_user_id, role: payload.role, token, identityShared: Boolean(payload.user_id) };
  next();
}
export function ensureChannelMatches(req: TwitchExtensionRequest, res: Response, channelID: string): boolean {
  if (req.extension?.channelID !== channelID) { res.status(403).json({ error: true, message: 'Extension channel mismatch', status: 403 }); return false; }
  return true;
}
