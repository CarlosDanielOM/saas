// Run: node --test dimadb/server/test/ (dependency-free; the image copies only server/*.mjs, not this folder)
import assert from 'node:assert/strict';
import test from 'node:test';
import { createConnectionRegistry } from '../connections.mjs';
import { clientUrl } from '../redis-url.mjs';

test('cache URLs without credentials are unchanged', () => {
  assert.equal(clientUrl('redis://10.10.0.23:6379'), 'redis://10.10.0.23:6379');
  assert.equal(clientUrl('redis://dragonfly:6379'), 'redis://dragonfly:6379');
});

test('a password alone authenticates the default user', () => {
  assert.equal(clientUrl('redis://:p%40ss@10.10.0.23:6379'), 'redis://default:p%40ss@10.10.0.23:6379');
  assert.equal(clientUrl('redis://admin:secret@10.10.0.23:6379'), 'redis://admin:secret@10.10.0.23:6379');
});

test('a malformed URL never echoes its credentials', () => {
  assert.throws(() => clientUrl('redis://app:TOPSECRET@bad host:6379'), (error) => error.message === 'Invalid Redis URL' && !('input' in error));
});

test('environment connections keep credentials in the URL and mask them in listings', () => {
  const previous = process.env.DIMADB_REDIS_DRAGONFLY;
  process.env.DIMADB_REDIS_DRAGONFLY = 'redis://default:s3cret@10.10.0.23:6379';
  try {
    const registry = createConnectionRegistry({ connections: () => [] });
    const row = registry.require('env:dragonfly', 'redis');
    assert.equal(clientUrl(registry.resolveUrl(row)), 'redis://default:s3cret@10.10.0.23:6379');
    assert.equal(registry.list().find((item) => item.id === 'env:dragonfly').url, 'redis://default:***@10.10.0.23:6379');
  } finally {
    if (previous === undefined) delete process.env.DIMADB_REDIS_DRAGONFLY;
    else process.env.DIMADB_REDIS_DRAGONFLY = previous;
  }
});
