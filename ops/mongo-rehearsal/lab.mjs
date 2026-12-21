// Runs only in the isolated API-image client. Loopback source, synthetic users.
import { readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { networkInterfaces } from 'node:os';
import { createHash, randomBytes } from 'node:crypto';
import assert from 'node:assert/strict';
import { setTimeout as sleep } from 'node:timers/promises';
import mongoose from 'mongoose';
import { MongoClient, BSON } from 'mongodb';


const [action, scale, destinationVersion] = process.argv.slice(2);
const users = JSON.parse(readFileSync('users.json'));
const catalog = JSON.parse(readFileSync('catalog.json'));
const ns = 'domdimabot';
const scratch = users.scratch;
if (scratch) {
  assert.match(scratch, /^saas_lab_[0-9a-f]{24}$/);
  assert.equal(destinationVersion, '9.0.8');
} else assert(Object.values(networkInterfaces()).flat().every(i => i.internal));
const sourceUri = 'mongodb://127.0.0.1:27017';
const local = new MongoClient(sourceUri, { serverSelectionTimeoutMS: 3000, authSource: 'admin',
  auth: { username: 'sourceAdmin', password: users.sourceAdmin } });
const tls = { tls: true, tlsCAFile: '/app/ca.pem', serverSelectionTimeoutMS: 5000 };
const credentials = username => ({ authSource: 'admin', auth: { username, password: users[username] } });
const uri = 'mongodb://localhost:27018/domdimabot?replicaSet=rs0';
const host = '10.10.0.21:27017';
const clientUri = user => scratch
  ? `mongodb://${scratch}_${user}:${users[user]}@${host}/${scratch}?authSource=admin&replicaSet=rs0`
  : `mongodb://${user}:${users[user]}@localhost:27018/domdimabot?authSource=admin&replicaSet=rs0&tls=true&tlsCAFile=/app/ca.pem`;
const remote = scratch ? new MongoClient(clientUri('loader'), { serverSelectionTimeoutMS: 5000 }) :
  new MongoClient(uri, { ...tls, ...credentials('root') });
const metrics = scratch ? new MongoClient(clientUri('monitor'), { serverSelectionTimeoutMS: 5000 }) : remote;
const source = local.db(ns), target = remote.db(scratch || ns);
const admin = c => c.db('admin');
const sorted = definitions => [...definitions].sort((a, b) => a.name.localeCompare(b.name));
const expiry = idx => Object.hasOwn(idx, 'expireAfterSeconds');
const allIndexes = catalog.flatMap(c => c.indexes);
assert.equal(catalog.length, 131);
assert.equal(allIndexes.length, 477);
assert.equal(allIndexes.filter(expiry).length, 46);
assert.equal(allIndexes.filter(i => i.unique).length, 53);

async function init() {
  const first = new MongoClient(sourceUri);
  await admin(first).command({ createUser: 'sourceAdmin', pwd: users.sourceAdmin, roles: ['root'] });
  await first.close();
  await admin(local).command({ createUser: 'snapshot', pwd: users.snapshot, roles: [{ role: 'read', db: ns }] });
  if (scratch) {
    assert.equal((await admin(local).command({ buildInfo: 1 })).version, '8.2.6');
    assert.equal((await admin(remote).command({ buildInfo: 1 })).version, destinationVersion);
    const app = new MongoClient(clientUri('app'));
    for (const client of [remote, app, metrics]) {
      const h = await admin(client).command({ hello: 1 });
      assert(h.isWritablePrimary && h.primary === host && h.me === host && h.setName === 'rs0');
      assert.deepEqual(h.hosts, [host]);
      assert.equal(client.db().databaseName, scratch);
      await assert.rejects(client.db(ns).collection('scope_probe').findOne({}), { code: 13 });
    }
    await app.close();
    await empty(target);
    console.log('Private 9.0.8 primary confirmed, all test users denied application reads');
    return;
  }
  const bootstrap = new MongoClient('mongodb://127.0.0.1:27018', { ...tls, directConnection: true });
  const a = admin(bootstrap);
  await a.command({ replSetInitiate: { _id: 'rs0', members: [{ _id: 0, host: 'localhost:27018' }] } });
  for (let i = 0; i < 80 && !(await a.command({ hello: 1 })).isWritablePrimary; i++) await sleep(250);
  await a.command({ createUser: 'root', pwd: users.root, roles: ['root'] });
  await bootstrap.close();
  assert.equal((await admin(local).command({ buildInfo: 1 })).version, '8.2.6');
  assert.equal((await admin(remote).command({ buildInfo: 1 })).version, destinationVersion);
  assert.equal((await admin(remote).command({ hello: 1 })).setName, 'rs0');
  const role = (role, db = ns) => ({ role, db });
  for (const [user, roles] of Object.entries({
    app: [role('readWrite')], monitor: [role('read'), role('clusterMonitor', 'admin')],
    loader: [role('readWrite'), role('readWrite', 'interrupted')],
  })) await admin(remote).command({ createUser: user, pwd: users[user], roles });
  const wrong = new MongoClient('mongodb://127.0.0.2:27018', { ...tls, directConnection: true, serverSelectionTimeoutMS: 800 });
  await assert.rejects(wrong.connect(), /certificate|altnames/i);
  await wrong.close();
  console.log(destinationVersion, 'destination, rs0, verified TLS and wrong identity refusal passed');
}

function synthetic({ indexes, size, count }) {
  // Populate indexed paths including dotted keys. Use high cardinality and
  // incompressible padding rather than generating copies of a single string.
  const paths = new Map();
  for (const idx of indexes) for (const path of Object.keys(idx.key)) {
    if (path === '_id') continue;
    assert(!path.split('.').some(p => ['constructor', '__proto__', 'prototype'].includes(p)));
    paths.set(path, expiry(idx) || paths.get(path));
  }
  function row(n) {
    const doc = { _id: n };
    for (const [key, isDate] of paths) {
      const fields = key.split('.');
      let part = doc;
      for (const field of fields.slice(0, -1)) part = part[field] ??= {};
      part[fields.at(-1)] = isDate ? new Date(4102444800000 + n) : String(n);
    }
    if (n % 2 === 0) {
      // Exercise each partial predicate on a real subset, preserving different
      // values for the remaining fields of compound unique indexes.
      for (const { partialFilterExpression: filter } of indexes) {
        for (const [path, condition] of Object.entries(filter ?? {})) {
          const fields = path.split('.');
          assert(!fields.some(p => ['constructor', '__proto__', 'prototype'].includes(p)));
          let part = doc;
          for (const field of fields.slice(0, -1)) part = part[field] ??= {};
          part[fields.at(-1)] = condition && typeof condition === 'object'
            ? condition.$in?.[0] ?? String(n) : condition;
        }
      }
    }
    return doc;
  }
  const bytes = [100000, 100001].map(n => Math.max(0, Math.min(16384,
    Math.round(size / count) - BSON.calculateObjectSize(row(n)) - 10)));
  return n => ({ ...row(n), pad: randomBytes(bytes[n % 2]) });
}

async function indexes(db, c, staged) {
  const definitions = c.indexes.filter(i => i.name !== '_id_').map(i => {
    const spec = { ...i };
    if (staged) delete spec.expireAfterSeconds;
    return spec;
  });
  if (definitions.length) await db.command({ createIndexes: c.name, indexes: definitions });
}

async function seed() {
  for (const c of catalog) {
    assert.match(c.name, /^[a-zA-Z0-9_.-]+$/);
    assert.deepEqual(c.options, {});
    const collection = await source.createCollection(c.name, c.options);
    const count = scale === 'full' ? c.count : Math.min(10, c.count);
    if (count) {
      const make = synthetic(c);
      for (let i = 0; i < count; i += 1500) {
        const batch = Array.from({ length: Math.min(1500, count - i) }, (_, j) => make(i + j));
        await collection.insertMany(batch);
      }
    }
    await indexes(source, c, false);
  }
  // Additional sentinel in an excluded database.
  const canary = local.db('expiry_test').collection('items');
  await canary.createIndex({ at: 1 }, { expireAfterSeconds: 0 });
  await canary.insertOne({ at: new Date('2100-01-01') });
  const { objects, dataSize, indexes: total } = await source.stats();
  console.log({ objects, dataSize, indexes: total });
}

async function schema(db, staged) {
  const rows = await db.listCollections().toArray();
  assert.deepEqual(sorted(rows).map(c => c.name), sorted(catalog).map(c => c.name));
  for (const { name, options, indexes } of catalog) {
    const collection = rows.find(c => c.name === name);
    assert.equal(collection.type, 'collection');
    assert.deepEqual(collection.options, options);
    const actual = sorted(await db.collection(name).indexes());
    for (const index of actual) delete index.background;
    const expected = sorted(indexes).map(i => {
      const copy = { ...i };
      if (staged) delete copy.expireAfterSeconds;
      return copy;
    });
    assert.deepEqual(actual, expected);
    // Object equality alone ignores compound key order.
    actual.forEach((v, i) => assert.deepEqual(Object.entries(v.key), Object.entries(expected[i].key)));
  }
}

async function fingerprint(collection) {
  let count = 0;
  const hash = createHash('sha256');
  for await (const row of collection.find({}, { raw: true }).sort({ _id: 1 }).batchSize(2048)) {
    assert(Buffer.isBuffer(row));
    hash.update(row);
    count++;
  }
  return { count, digest: hash.digest('hex') };
}

async function locked() {
  assert.equal((await admin(local).command({ currentOp: 1 })).fsyncLock, true);
  const id = (await admin(local).command({ hello: 1 })).topologyVersion.processId.toString();
  assert.equal(id, readFileSync('locked', 'utf8'));
}

async function empty(db) {
  assert.equal((await db.listCollections().toArray()).length, 0, 'nonempty target refused');
}

async function frozen() {
  const { ttlMonitorEnabled } = await admin(local).command({ getParameter: 1, ttlMonitorEnabled: 1 });
  assert.equal(ttlMonitorEnabled, false);
  assert(!(await admin(local).command({ currentOp: 1 })).fsyncLock);
  return (await admin(local).command({ hello: 1 })).topologyVersion.processId.toString();
}

async function compare(stream = false) {
  const baseline = stream ? JSON.parse(readFileSync('baseline.json')) : null;
  if (stream) assert.equal(await frozen(), baseline.process);
  else await locked();
  for (const c of catalog) await indexes(target, c, true);
  await schema(source, false);
  assert.equal((await admin(metrics).command({ getParameter: 1, ttlMonitorEnabled: 1 })).ttlMonitorEnabled, true);
  const passes = async () => (await admin(metrics).command({ serverStatus: 1 })).metrics.ttl.passes;
  const beforePass = await passes();
  for (let i = 0; i < (scratch ? 90 : 50) && await passes() === beforePass; i++) await sleep(scratch ? 1000 : 200);
  assert(await passes() > beforePass);
  assert.equal((await target.collection('activity_logs').findOne({ _id: 0 })).expiresAt.getTime(), 0);
  await schema(target, true);
  console.time('ordered raw BSON comparison');
  let documents = 0;
  for (const c of catalog) {
    const before = await fingerprint(source.collection(c.name));
    if (stream) assert.deepEqual(before, baseline.collections[c.name]);
    assert.equal(before.count, scale === 'full' ? c.count : Math.min(10, c.count));
    assert.deepEqual(await fingerprint(target.collection(c.name)), before);
    documents += before.count;
  }
  console.timeEnd('ordered raw BSON comparison');
  if (stream) assert.equal(await frozen(), baseline.process);
  else await locked();
  assert.equal(await local.db('expiry_test').collection('items').countDocuments(), 1);
  console.log('Compared', documents, 'documents and all staged indexes');
}

async function clients() {
  await schema(target, false); // Go bootstrap must not add or replace anything.
  const monitor = new MongoClient(clientUri('monitor'), { serverSelectionTimeoutMS: 2500 });
  assert((await admin(monitor).command({ serverStatus: 1 })).connections.current > 0);
  assert((await monitor.db().command({ dbStats: 1, scale: 1 })).dataSize > 0);
  await target.collection('users').insertOne({ _id: 'lookup', accounts: [{ type: 'twitch', id: 'lab', name: 'Lab' }] });
  const result = await monitor.db().collection('users').findOne({
    accounts: { $elemMatch: { type: 'twitch', id: { $in: ['lab'] } } },
  }, { projection: { _id: 0, 'accounts.name': 1 }, maxTimeMS: 1000 });
  assert.equal(result.accounts[0].name, 'Lab');
  await assert.rejects(monitor.db().collection('users').insertOne({}), { code: 13 });
  const times = [];
  for (let i = 0; i < 30; i++) {
    const start = performance.now();
    await monitor.db().command({ ping: 1 });
    times.push(performance.now() - start);
  }
  console.log(scratch ? 'Private network ping p95 ms' : 'Loopback ping p95 ms', times.sort((a, b) => a - b)[28].toFixed(3));
  await monitor.close();
  await mongoose.connect(clientUri('app'), { autoIndex: false, autoCreate: false, monitorCommands: true });
  const m = mongoose.connection.getClient();
  await assert.rejects(m.db('unrelated').collection('x').findOne({}), { code: 13 });
  process.env.SECRET_KEY = randomBytes(16).toString('hex');
  const { recordFollowLedgerStart } = await import('./dist/utils/follow_ledger.js');
  const { FollowRelationshipLedgerSchema: model } = await import('./dist/schemas/follow_relationship_ledger.schema.js');
  await model.createIndexes();
  await schema(target, false);
  let commits = 0;
  m.on('commandSucceeded', event => { if (event.commandName === 'commitTransaction') commits++; });
  const event = { follower_id: 'lab1', followed_id: 'lab2' };
  await recordFollowLedgerStart(event);
  await recordFollowLedgerStart({ follower_id: 'lab2', followed_id: 'lab1' });
  await Promise.all([recordFollowLedgerStart(event), recordFollowLedgerStart(event)]);
  assert(commits >= 4);
  assert.equal(await model.countDocuments({ ...event, status: 'active', mutual: true }), 1);
  assert.equal(await model.countDocuments({ ...event, status: 'ended' }), 2);
  console.log({ commits, mongoose: mongoose.version });
  await mongoose.disconnect();
  await mongoose.connect(clientUri('app'), { autoIndex: false, autoCreate: false });
  assert.equal(await model.countDocuments({ ...event, status: 'active' }), 1);
  // Separate, post-comparison audit. Do not silently add an index or create
  // a collection when a code definition has no match in the sampled catalog.
  for (const file of readdirSync('./dist/schemas').filter(f => f.endsWith('.schema.js'))) {
    await import('./dist/schemas/' + file);
  }
  let covered = 0;
  const pending = [];
  for (const candidate of Object.values(mongoose.models)) {
    if (!candidate.schema.indexes().length) continue;
    if (!catalog.some(c => c.name === candidate.collection.name)) {
      pending.push([candidate.collection.name, 'absent']);
      continue;
    }
    const diff = await candidate.diffIndexes();
    if (diff.toCreate.length) pending.push([candidate.collection.name, diff.toCreate.length]);
    else covered++;
  }
  console.log('Mongoose indexed models covered', covered, 'unresolved', pending);
  await mongoose.disconnect();
  assert.equal(pending.length, 0);
}

async function verifyInterrupted() {
  const partial = remote.db('interrupted');
  assert.equal(await partial.collection('activity_logs').countDocuments(), scale === 'full'
    ? catalog.find(c => c.name === 'activity_logs').count : 10);
  await assert.rejects(empty(partial), /nonempty target refused/);
  const test = partial.collection('types');
  await test.insertOne({ value: BSON.Long.fromNumber(1) });
  const first = await fingerprint(test);
  await test.updateOne({}, { $set: { value: 1 } });
  assert.notDeepEqual(await fingerprint(test), first);
}

async function main() {
  switch (action) {
    case 'init': return init();
    case 'seed': return seed();
    case 'pause-expiry': {
      const a = admin(local);
      const initial = await a.command({ getParameter: 1, ttlMonitorEnabled: 1 });
      assert.equal(initial.ttlMonitorEnabled, true);
      writeFileSync('ttl-original', JSON.stringify(initial.ttlMonitorEnabled), { flag: 'wx' });
      await a.command({ setParameter: 1, ttlMonitorEnabled: false });
      const busy = async () => (await a.command({ currentOp: 1, active: true })).inprog
        .some(op => /TTLMonitor/i.test(op.desc));
      for (let i = 0; i < 50 && await busy(); i++) await sleep(200);
      assert(!(await busy()));
      await frozen();
      // Only test data. Create overdue rows after stopping the expiry worker.
      for (const col of [source.collection('activity_logs'), local.db('expiry_test').collection('items')]) {
        const activity = col.collectionName === 'activity_logs';
        assert.equal((await col.updateOne(activity ? { _id: 0 } : {},
          { $set: { [activity ? 'expiresAt' : 'at']: new Date(0) } })).matchedCount, 1);
      }
      return;
    }
    case 'baseline': {
      const process = await frozen();
      await schema(source, false);
      const collections = Object.create(null);
      for (const c of catalog) collections[c.name] = await fingerprint(source.collection(c.name));
      writeFileSync('baseline.json', JSON.stringify({ process, collections }), { flag: 'wx', mode: 0o600 });
      return;
    }
    case 'prepare-stream': {
      if (!scratch) await verifyInterrupted();
      assert.equal(await frozen(), JSON.parse(readFileSync('baseline.json')).process);
      // The control database can still accept writes during the transfer.
      await local.db('expiry_test').collection('unrelated').insertOne({ ok: true });
      await empty(target);
      for (const c of catalog) await target.createCollection(c.name, c.options);
      await assert.rejects(empty(target), /nonempty target refused/);
      return;
    }
    case 'compare-stream': {
      await compare(true);
      // A late source mutation must invalidate the baseline even when
      // the number of rows stays unchanged.
      const col = source.collection('activity_logs');
      const original = JSON.parse(readFileSync('baseline.json')).collections.activity_logs;
      await col.updateOne({ _id: 0 }, { $set: { drift: BSON.Long.fromNumber(1) } });
      assert.notDeepEqual(await fingerprint(col), original);
      await col.updateOne({ _id: 0 }, { $unset: { drift: '' } });
      assert.deepEqual(await fingerprint(col), original);
      return;
    }
    case 'resume-expiry': {
      const original = JSON.parse(readFileSync('ttl-original', 'utf8'));
      await admin(local).command({ setParameter: 1, ttlMonitorEnabled: original });
      assert.equal((await admin(local).command({ getParameter: 1, ttlMonitorEnabled: 1 })).ttlMonitorEnabled, original);
      const col = local.db('expiry_test').collection('items');
      for (let i = 0; i < 50 && await col.countDocuments(); i++) await sleep(200);
      assert.equal(await col.countDocuments(), 0);
      return;
    }
    case 'lock': {
      const h = await admin(local).command({ hello: 1 });
      assert(!h.setName);
      assert.equal((await admin(local).command({ fsync: 1, lock: true })).lockCount, 1);
      await admin(local).command({ setParameter: 1, ttlMonitorEnabled: true });
      writeFileSync('locked', h.topologyVersion.processId.toString());
      return locked();
    }
    case 'unlock':
      assert.equal((await admin(local).command({ fsyncUnlock: 1 })).lockCount, 0);
      const canary = local.db('expiry_test').collection('items');
      for (let i = 0; i < 50 && await canary.countDocuments(); i++) await sleep(200);
      assert.equal(await canary.countDocuments(), 0);
      return;
    case 'prepare': {
      await locked();
      await verifyInterrupted();
      await empty(target);
      for (const c of catalog) await target.createCollection(c.name, c.options);
      console.log('Partial restore refused and BSON type drift detected');
      return;
    }
    case 'compare': return compare();
    case 'activate':
      await schema(target, true);
      for (const c of catalog) for (const idx of c.indexes.filter(expiry)) {
        await target.command({ collMod: c.name, index: { name: idx.name, expireAfterSeconds: idx.expireAfterSeconds } });
      }
      await schema(target, false);
      const expired = () => target.collection('activity_logs').countDocuments({ _id: 0 });
      for (let i = 0; i < (scratch ? 90 : 50) && await expired(); i++) await sleep(scratch ? 1000 : 200);
      assert.equal(await expired(), 0);
      console.log('Destination retained expired sentinel through staged TTL pass and removed it after activation');
      return;
    case 'clients': return clients();
    default: throw new Error('Unexpected phase');
  }
}
try {
  await main();
  await local.close();
  await remote.close();
  if (scratch) await metrics.close();
  process.exit(0); // imported application modules can leave timers running
} catch (error) {
  console.error(action, error.name, error.code, error.stack?.split('\n').filter(l => l.includes('lab.mjs')).slice(-3));
  process.exit(1);
}
