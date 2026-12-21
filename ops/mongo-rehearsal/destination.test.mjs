import { test } from 'node:test';
import assert from 'node:assert/strict';
import { checkRoute, endpoint, identity, inspect, handshake } from './destination.mjs';
import { createServer } from 'node:tls';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
import { once } from 'node:events';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const address = '10.10.0.21:27017';
const good = { me: address, hosts: [address], primary: address, setName: 'rs0', isWritablePrimary: true };

test('only configured host and safe options', () => {
  const uri = 'mongodb://test:fixture@' + address + '/admin?authSource=admin&replicaSet=rs0';
  assert.equal(endpoint(uri).username, 'test');
  assert.equal(endpoint(uri, true).username, 'test');
  assert.throws(() => endpoint(uri + '&tls=true', true));
  const route = { dst: '10.10.0.21', dev: 'enp7s0', prefsrc: '10.10.0.10' };
  checkRoute([route]);
  for (const bad of [{ dst: '10.10.0.22' }, { dev: 'eth0' }, { prefsrc: '127.0.0.1' }]) {
    assert.throws(() => checkRoute([{ ...route, ...bad }]));
  }
  assert.equal(endpoint(uri + '&tls=true').username, 'test');
  for (const bad of [uri + '&tls=false', uri + '&tls=true&tls=true', uri + '&tlsInsecure=true', uri.replace('rs0','rs2'), uri.replace(address,'localhost'),
    uri + '&replicaSet=rs0']) assert.throws(() => endpoint(bad));
  for (const bad of [{ primary: 'x' }, { hosts: [address,'x'] }, { setName: 'other' },
    { isWritablePrimary: false }]) assert.throws(() => identity({ ...good, ...bad }));
});

test('reject a nonempty destination or wrong version', async () => {
  const fake = (version, databases, collections) => ({ db: () => ({
    command: async command => command.hello ? good : command.buildInfo ? { version } : { databases },
    listCollections: () => ({ toArray: async () => collections }),
  }) });
  await inspect(fake('9.0.8', [], []));
  await assert.rejects(inspect(fake('8.2.6', [], [])));
  await assert.rejects(inspect(fake('9.0.8', [{}], [])));
  await assert.rejects(inspect(fake('9.0.8', [], [{}])));
});

test('reject unknown CA and wrong server name before authentication', async t => {
  const cwd = mkdtempSync(join(tmpdir(), 'mongo-tls-'));
  t.after(() => rmSync(cwd, { recursive: true }));
  execFileSync('openssl', ['req','-newkey','rsa:2048','-x509','-nodes','-days','1',
    '-subj','/CN=lab','-addext','subjectAltName=IP:127.0.0.1','-keyout','key','-out','cert'], { cwd, stdio: 'ignore' });
  const cert = readFileSync(join(cwd, 'cert'));
  const server = createServer({ cert, key: readFileSync(join(cwd, 'key')) });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => server.close());
  const { port } = server.address();
  await handshake('127.0.0.1', port, cert);
  await assert.rejects(handshake('127.0.0.1', port));
  const other = createServer({ cert, key: readFileSync(join(cwd, 'key')) });
  other.listen(0, '127.0.0.2');
  await once(other, 'listening');
  t.after(() => other.close());
  await assert.rejects(handshake('127.0.0.2', other.address().port, cert), { code: 'ERR_TLS_CERT_ALTNAME_INVALID' });
});
