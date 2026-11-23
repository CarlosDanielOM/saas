// node-redis options for REDIS_URL (the shared cache server: Valkey since 2026-11, Dragonfly before).
// Credentials may be in the URL, percent-encoded. A password without a username authenticates the `default`
// user: node-redis would send the bare `AUTH <password>`, which Valkey refuses while that user has no
// password, whereas `AUTH default <password>` is accepted there and means the same once a password is set.
export function redisOptions(url) {
  let parsed;
  // Never rethrow the parser's error: it carries the input, which may hold credentials.
  try { parsed = new URL(url); } catch { throw new Error('REDIS_URL is not a valid URL'); }
  if (parsed.protocol !== 'redis:' && parsed.protocol !== 'rediss:') throw new Error('REDIS_URL must start with redis:// or rediss://');
  if (parsed.password && !parsed.username) parsed.username = 'default';
  return { url: parsed.toString() };
}

