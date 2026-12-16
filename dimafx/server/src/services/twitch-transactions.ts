import type { VerifiedBitsTransaction } from '../middleware/twitch-extension-auth.js';

type Lookup = 'confirmed' | 'mismatch' | 'pending';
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
  broadcaster_id: string;
  user_id: string;
  product_type: string;
  product_data?: { sku?: string; cost?: { type?: string; amount?: number }; inDevelopment?: boolean };
}

// A signed receipt identifies the product and payer. Only Helix identifies the broadcaster.
// Never turn an outage or a not-yet-indexed transaction into a final checkout failure.
export async function confirmTransaction(bits: VerifiedBitsTransaction, channel: string): Promise<Lookup> {
  if (bits.inDevelopment) return process.env.DIMAFX_ALLOW_DEVELOPMENT_PRODUCTS === 'true' ? 'confirmed' : 'mismatch';
  const clientId = process.env.TWITCH_EXTENSION_CLIENT_ID;
  if (!clientId) return 'pending';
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
    if (!response.ok) return 'pending';
    const { data } = await response.json() as { data: Transaction[] };
    const transaction = data.find(tx => tx.id === bits.transactionID);
    if (!transaction) return 'pending';
    const product = transaction.product_data;
    if (!product?.cost || !transaction.broadcaster_id || !transaction.user_id) return 'pending';
    return transaction.broadcaster_id === channel && transaction.user_id === bits.userID &&
      transaction.product_type === 'BITS_IN_EXTENSION' && product.sku === bits.sku &&
      product.cost.type === 'bits' && product.cost.amount === bits.amount && !product.inDevelopment
      ? 'confirmed' : 'mismatch';
  } catch {
    return 'pending';
  }
}
