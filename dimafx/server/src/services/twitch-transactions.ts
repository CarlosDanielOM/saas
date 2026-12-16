import { recentTransaction, type VerifiedBitsTransaction, type SignedBitsReceipt } from '../middleware/twitch-extension-auth.js';

type Lookup = VerifiedBitsTransaction | 'mismatch' | 'pending';
type Token = { value: string; validUntil: number };
let cached: Token | undefined;
let refreshing: Promise<Token> | undefined;

async function issueToken(clientId: string): Promise<Token> {
  const secret = process.env.TWITCH_EXTENSION_CLIENT_SECRET;
  if (!secret) throw new Error('DimaFX Twitch API credentials unavailable');
  const response = await fetch('https://id.twitch.tv/oauth2/token', {
    method: 'POST', redirect: 'error', signal: AbortSignal.timeout(4500),
    body: new URLSearchParams({ client_id: clientId, client_secret: secret, grant_type: 'client_credentials' }),
  });
  if (!response.ok) throw new Error('DimaFX Twitch app authorization unavailable');
  const data = await response.json() as { access_token?: string; expires_in?: number };
  if (!data.access_token || !data.expires_in) throw new Error('Incomplete Twitch token response');
  return cached = { value: data.access_token, validUntil: Date.now() + (data.expires_in - 60) * 1000 };
}

interface Transaction {
  id: string;
  timestamp: string;
  broadcaster_id: string;
  user_id: string;
  product_type: string;
  product_data?: { sku?: string; cost?: { type?: string; amount?: number }; inDevelopment?: boolean };
}

// A valid signature alone cannot establish the channel. Test transactions are
// also indexed by Helix, so require attribution and a matching payer in both modes.
export async function confirmTransaction(bits: SignedBitsReceipt, channel: string, warn?: (reason: string) => void): Promise<Lookup> {
  const pending = (reason: string) => { warn?.(reason); return 'pending' as const; };
  const clientId = process.env.TWITCH_EXTENSION_CLIENT_ID;
  if (!clientId) return pending('configuration');
  try {
    const token = cached && cached.validUntil > Date.now() ? cached :
      await (refreshing ??= issueToken(clientId).finally(() => { refreshing = undefined; }));
    const url = new URL('https://api.twitch.tv/helix/extensions/transactions');
    url.search = new URLSearchParams({ extension_id: clientId, id: bits.transactionID }).toString();
    const response = await fetch(url, {
      headers: { 'Client-Id': clientId, Authorization: 'Bearer ' + token.value },
      redirect: 'error', signal: AbortSignal.timeout(5000),
    });
    if (response.status === 401 && cached === token) cached = undefined;
    if (!response.ok) return pending('helix-http');
    const { data } = await response.json() as { data: Transaction[] };
    const transaction = data.find(tx => tx.id === bits.transactionID);
    if (!transaction) return pending('not-indexed');
    const product = transaction.product_data;
    if (!product?.cost || !product.sku || !transaction.broadcaster_id || !transaction.user_id || !transaction.timestamp) return pending('incomplete');
    const { amount, type } = product.cost;
    const time = Date.parse(transaction.timestamp);
    const dev = product.inDevelopment;
    if (typeof dev !== 'boolean') return pending('development-flag');
    if (transaction.broadcaster_id !== channel || transaction.user_id !== bits.userID ||
        transaction.product_type !== 'BITS_IN_EXTENSION' || !recentTransaction(time) ||
        typeof type !== 'string' || type.toLowerCase() !== 'bits' || typeof amount !== 'number' || !Number.isSafeInteger(amount) || amount < (dev ? 0 : 1) ||
        (dev && process.env.DIMAFX_ALLOW_DEVELOPMENT_PRODUCTS !== 'true') ||
        (bits.inDevelopment === true && !dev) ||
        (bits.sku !== undefined && product.sku !== bits.sku) ||
        (bits.amount !== undefined && amount !== bits.amount && !(dev && bits.amount === 0))) {
      warn?.('helix-mismatch');
      return 'mismatch';
    }
    return { transactionID: transaction.id, userID: transaction.user_id, sku: product.sku,
      amount: dev ? 0 : amount, time: new Date(time).toISOString(), inDevelopment: dev };
  } catch {
    return pending('lookup-failed');
  }
}
