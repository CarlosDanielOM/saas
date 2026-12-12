import assert from 'node:assert/strict';
import test from 'node:test';
import { PeerDirectory } from './peer-directory.js';

test('channel recipients follow replacements, reconnects and lease expiry', () => {
  const peers = new PeerDirectory<{ channel: string }>();
  const first = { channel: 'one' }, second = { channel: 'one' }, replacement = { channel: 'two' };
  peers.set('a', first).set('b', second).set('b', second);
  assert.deepEqual([...peers.forChannel('one')], [first, second]);
  peers.set('a', replacement);
  assert.deepEqual([...peers.forChannel('one')], [second]);
  assert.deepEqual([...peers.forChannel('two')], [replacement]);
  const reconnected = { channel: 'two' };
  peers.set('a', reconnected);
  assert(!peers.forChannel('two').has(replacement));
  assert(peers.forChannel('two').has(reconnected));
  assert(peers.delete('b'));
  assert(!peers.delete('b'));
  assert.equal(peers.forChannel('one').size, 0);
  peers.clear();
  assert.equal(peers.forChannel('two').size, 0);
  assert.equal(peers.size, 0);
});
