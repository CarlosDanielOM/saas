// A password without a username authenticates the `default` user. node-redis would otherwise send the bare
// `AUTH <password>`, which Valkey (the cache server since 2026-11) refuses while that user has no password;
// `AUTH default <password>` is accepted there and means the same once a password is set.
export function clientUrl(url) {
  let parsed;
  // Never rethrow the parser's error: it carries the input, which may hold credentials.
  try {
    parsed = new URL(url);
  } catch {
    throw Object.assign(new Error('Invalid Redis URL'), { status: 400 });
  }
  if (parsed.password && !parsed.username) {
    parsed.username = 'default';
  }
  return parsed.toString();
}
