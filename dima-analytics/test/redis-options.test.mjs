import assert from 'node:assert/strict';
import test from 'node:test';
import { redisOptions } from '../src/redis-options.mjs';

test('REDIS_URL without credentials is used as is', () => {
  assert.deepEqual(redisOptions('redis://10.10.0.23:6379'), { url: 'redis://10.10.0.23:6379' });
  assert.deepEqual(redisOptions('redis://dragonfly:6379/0'), { url: 'redis://dragonfly:6379/0' });
});

test('a password alone authenticates the default user; encoded credentials stay encoded', () => {
  assert.deepEqual(redisOptions('redis://:p%40ss%3Aw@10.10.0.23:6379'), { url: 'redis://default:p%40ss%3Aw@10.10.0.23:6379' });
  assert.deepEqual(redisOptions('redis://analytics:secret@10.10.0.23:6379'), { url: 'redis://analytics:secret@10.10.0.23:6379' });
});

test('only redis URLs are accepted', () => {
  assert.throws(() => redisOptions('http://10.10.0.23:6379'), /redis:\/\//);
  assert.throws(() => redisOptions('10.10.0.23:6379'));
  // The parser's own error carries the input; ours must not echo credentials.
  assert.throws(() => redisOptions('redis://app:TOPSECRET@bad host:6379'), (error) => !String(error.message).includes('TOPSECRET') && !('input' in error));
});
