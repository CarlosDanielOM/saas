// One generated-data test on the empty destination. Only this host process
// holds the admin login. No administrative credentials enter the test.
import { randomBytes } from 'node:crypto';
import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { connectDestination, inspect, identity } from './destination.mjs';

const db = 'saas_lab_' + randomBytes(12).toString('hex');
const owner = randomBytes(24).toString('hex');
const roles = {
  loader: [{ role: 'readWrite', db }, { role: 'dbAdmin', db }],
  app: [{ role: 'readWrite', db }],
  monitor: [{ role: 'read', db }, { role: 'clusterMonitor', db: 'admin' }],
};
const secrets = { scratch: db };
let child, stopping = false;
for (const signal of ['SIGINT', 'SIGTERM']) process.on(signal, () => {
  if (stopping) return;
  stopping = true;
  child?.kill('SIGTERM');
});

async function exercise(args) {
  const script = fileURLToPath(new URL('rehearse.py', import.meta.url));
  child = spawn('python3', ['-B', script, '--scratch', '--stream', ...args], {
    detached: true, // parent forwards one signal even for a terminal interrupt
    stdio: ['pipe', 'inherit', 'inherit'],
    env: { HOME: process.env.HOME, PATH: process.env.PATH },
  });
  const result = new Promise((resolve, reject) => {
    child.once('error', reject);
    child.once('close', resolve);
  });
  child.stdin.on('error', () => child?.kill('SIGTERM'));
  child.stdin.end(JSON.stringify(secrets));
  const code = await result;
  child = null;
  if (code !== 0 || stopping) throw new Error('test failed');
}

async function main() {
  const [, , mode, ...args] = process.argv;
  if (mode !== '--private-network') throw new Error('explicit transport required');
  const client = await connectDestination(true, 60000);
  const admin = client.db('admin');
  const names = Object.keys(roles).map(key => ({ user: db + '_' + key, db: 'admin' }));
  const accounts = async () => (await admin.command({ usersInfo: names })).users;
  async function checkClean() {
    await inspect(client);
    const list = await admin.command({ listDatabases: 1, authorizedDatabases: false, nameOnly: true });
    const { users } = await admin.command({ usersInfo: 1, filter: { user: { $regex: '^saas_lab_' } } });
    if (list.databases.some(row => !['local','config','admin'].includes(row.name)) || users.length)
      throw new Error('destination in use');
  }
  let started = false;
  try {
    await checkClean();
    const stats = await admin.command({ dbStats: 1 });
    if (!(stats.fsTotalSize - stats.fsUsedSize > 16 * 1024 ** 3)) throw new Error('low space');
    const { ttlMonitorEnabled } = await admin.command({ getParameter: 1, ttlMonitorEnabled: 1 });
    if (!ttlMonitorEnabled) throw new Error('expiry disabled');
    console.log('Isolated synthetic namespace', db);
    started = true;
    for (const [key, grants] of Object.entries(roles)) {
      if (stopping) throw new Error('interrupted');
      secrets[key] = randomBytes(24).toString('hex');
      await admin.command({ createUser: db + '_' + key, pwd: secrets[key], roles: grants,
        mechanisms: ['SCRAM-SHA-256'], customData: { owner } });
    }
    if (!stopping) await exercise(args);
  } finally {
    try {
      if (started) {
        identity(await admin.command({ hello: 1 }));
        const mine = (await accounts()).filter(u => u.customData?.owner === owner);
        // Revoke only accounts created in this process. Never drop a database.
        let failed = false;
        for (const u of mine) {
          try { await admin.command({ dropUser: u.user }); } catch { failed = true; }
        }
        if ((await accounts()).length) throw new Error('verify scratch ownership');
        const lab = client.db(db);
        const collections = await lab.listCollections({}, { nameOnly: true }).toArray();
        if (collections.length && mine.length !== names.length) throw new Error('unowned collection');
        for (const c of collections) {
          try { await lab.collection(c.name).drop(); } catch { failed = true; }
        }
        await checkClean();
        if (failed || (await lab.listCollections().toArray()).length) throw new Error('scratch cleanup');
        console.log('Verified test accounts and collections removed. Application database absent.');
      }
    } finally { await client.close(); }
  }
}
try { await main(); } catch (error) {
  console.error('Scratch rehearsal blocked', error.name, error.codeName || error.code || '', db);
  process.exitCode = 1;
}
