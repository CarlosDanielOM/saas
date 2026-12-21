// Operator setup only. Never invoked by a rehearsal. Never replace existing
// accounts or credentials. Verify the destination is still empty on both sides.
import assert from 'node:assert/strict';
import { randomBytes } from 'node:crypto';
import { homedir } from 'node:os';
import { join } from 'node:path';
import { openSync, closeSync, writeFileSync, fsyncSync, lstatSync, readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { connectDestination, identity, inspect } from './destination.mjs';

const db = 'domdimabot';
const grants = {
  domdimabot_app: [{ role: 'readWrite', db }],
  observability_monitor: [{ role: 'clusterMonitor', db: 'admin' }, { role: 'read', db }],
};
const folder = join(homedir(), '.local/state/mongo-prep-1221');
const file = join(folder, 'destination-users.json');
const { MongoClient } = createRequire(new URL('../../dimabot/package.json', import.meta.url))('mongodb');
function check(ok) { if (!ok) throw new Error('precondition failed'); }
function secure(path, directory) {
  const stat = lstatSync(path);
  check((directory ? stat.isDirectory() : stat.isFile()) && stat.uid === process.getuid() && !(stat.mode & 0o077));
}
function persist(record) {
  const fd = openSync(file, 'wx', 0o600);
  try { writeFileSync(fd, JSON.stringify(record)); fsyncSync(fd); } finally { closeSync(fd); }
  const parent = openSync(folder, 'r');
  try { fsyncSync(parent); } finally { closeSync(parent); }
}
async function verify(name, password, roles) {
  check(typeof password === 'string' && /^[0-9a-f]{64}$/.test(password));
  const client = new MongoClient('mongodb://10.10.0.21:27017/domdimabot?authSource=admin&replicaSet=rs0', {
    auth: { username: name, password }, directConnection: true, tls: false,
    authMechanism: 'SCRAM-SHA-256', connectTimeoutMS: 4000, serverSelectionTimeoutMS: 6000, socketTimeoutMS: 10000,
  });
  try {
    const admin = client.db('admin');
    identity(await admin.command({ hello: 1 }));
    const { authInfo } = await admin.command({ connectionStatus: 1 });
    assert.deepEqual(authInfo.authenticatedUsers, [{ user: name, db: 'admin' }]);
    const actual = authInfo.authenticatedUserRoles;
    check(actual.length === roles.length && roles.every(r => actual.some(a => a.role === r.role && a.db === r.db)));
    check((await client.db().listCollections({}, { nameOnly: true }).toArray()).length === 0);
    if (name === 'domdimabot_app') {
      await assert.rejects(admin.command({ serverStatus: 1 }), { code: 13 });
    } else {
      await assert.rejects(admin.command({ usersInfo: 1 }), { code: 13 });
      check((await admin.command({ serverStatus: 1 })).connections.current > 0);
      check((await client.db().command({ dbStats: 1 })).objects === 0);
    }
  } finally { await client.close(); }
}

let phase = 'arguments';
async function main() {
  const [action, mode, ...extra] = process.argv.slice(2);
  check(['check', 'create', 'verify'].includes(action) && mode === '--private-network' && !extra.length);
  phase = 'private directory';
  secure(folder, true);
  phase = 'destination';
  const client = await connectDestination(true);
  try {
    await inspect(client);
    const admin = client.db('admin');
    const names = Object.keys(grants).map(user => ({ user, db: 'admin' }));
    if (action !== 'verify') {
      phase = 'account collisions';
      check(!(await admin.command({ usersInfo: names })).users.length);
      phase = 'local file collision';
      check(!lstatSync(file, { throwIfNoEntry: false }));
      if (action === 'check') return;
      phase = 'private credential storage';
      const record = Object.fromEntries(names.map(({ user }) => [user, randomBytes(32).toString('hex')]));
      persist(record);
      for (const { user } of names) {
        phase = 'create ' + user;
        await admin.command({ createUser: user, pwd: record[user], roles: grants[user], mechanisms: ['SCRAM-SHA-256'] });
      }
    }
    phase = 'read credentials';
    secure(file, false);
    const record = JSON.parse(readFileSync(file, 'utf8'));
    for (const [user, roles] of Object.entries(grants)) {
      phase = 'verify ' + user;
      await verify(user, record[user], roles);
    }
    phase = 'empty destination';
    await inspect(client);
  } finally { await client.close(); }
}
try {
  await main();
  console.log('Destination account operation passed', process.argv[2]);
} catch (error) {
  console.error('Destination account operation stopped at', phase, error.codeName || error.code || '');
  process.exitCode = 1;
}
