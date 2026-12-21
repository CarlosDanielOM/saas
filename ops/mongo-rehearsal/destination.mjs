// Read-only destination preflight. Load MONGO_ADMIN_URI privately inside the
// operator shell. Never pass a URI in argv or print a provider error message.
import { execFileSync } from 'node:child_process';
import { createRequire } from 'node:module';
import { readFileSync } from 'node:fs';
import { connect } from 'node:tls';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { resolve } from 'node:path';

const address = '10.10.0.21:27017';
const database = 'domdimabot';
const require = createRequire(import.meta.url);
class PreflightError extends Error {}
function check(ok, message) {
  if (!ok) throw new PreflightError(message);
}

export function checkRoute(routes) {
  check(routes.length === 1 && routes[0].dst === '10.10.0.21' &&
    routes[0].dev === 'enp7s0' && routes[0].prefsrc === '10.10.0.10', 'Unexpected private route');
}

export function endpoint(raw, privateNetwork = false) {
  const uri = new URL(raw);
  check(uri.protocol === 'mongodb:' && uri.host === address && uri.username && uri.password &&
    ['', '/', '/admin', '/domdimabot'].includes(uri.pathname) && !uri.hash, 'Wrong server');
  const opts = uri.searchParams;
  if (privateNetwork) check(!opts.has('tls') && !opts.has('tlsCAFile'), 'Unexpected transport options');
  if (opts.getAll('tls').length === 1 && opts.get('tls') === 'true') opts.delete('tls');
  // The trusted CA comes from the operator, never from an unverified URI.
  if (opts.getAll('tlsCAFile').length === 1 && opts.get('tlsCAFile') === process.env.MONGO_CA_FILE) opts.delete('tlsCAFile');
  check(opts.size === 2 && opts.get('authSource') === 'admin' && opts.get('replicaSet') === 'rs0',
    'Unexpected connection options');
  return { username: decodeURIComponent(uri.username), password: decodeURIComponent(uri.password) };
}

export function identity(hello) {
  check(hello.isWritablePrimary && hello.setName === 'rs0' && hello.me === address &&
    hello.primary === address && hello.hosts?.length === 1 && hello.hosts[0] === address &&
    !hello.arbiters?.length && !hello.passives?.length, 'Unexpected topology');
}

export async function inspect(client) {
  const admin = client.db('admin');
  identity(await admin.command({ hello: 1 }));
  const { version } = await admin.command({ buildInfo: 1 });
  check(version === '9.0.8', 'Unrehearsed server version');
  const listing = await admin.command({ listDatabases: 1, authorizedDatabases: false,
    nameOnly: true, filter: { name: database } });
  check(listing.databases.length === 0, 'Destination database already exists');
  check((await client.db(database).listCollections({}, { nameOnly: true }).toArray()).length === 0,
    'Unexpected destination collections');
}

export function handshake(host, port, ca) {
  return new Promise((accept, reject) => {
    const socket = connect({ host, port, ca, rejectUnauthorized: true, minVersion: 'TLSv1.2' });
    socket.setTimeout(4000, () => socket.destroy(new Error('TLS timeout')));
    socket.once('error', reject);
    socket.once('close', () => reject(new Error('TLS connection closed')));
    socket.once('secureConnect', () => {
      if (!socket.authorized) reject(new Error('TLS identity not verified'));
      else accept();
      socket.destroy();
    });
  });
}

export async function connectDestination(privateNetwork = false, socketTimeoutMS = 10000) {
  check(typeof privateNetwork === 'boolean', 'Invalid transport');
  if (privateNetwork) {
    check(!process.env.MONGO_CA_FILE, 'Unexpected CA in private mode');
    checkRoute(JSON.parse(execFileSync('ip', ['-j', '-4', 'route', 'get', '10.10.0.21'])));
  }
  const ca = process.env.MONGO_CA_FILE ? readFileSync(process.env.MONGO_CA_FILE) : undefined;
  if (!privateNetwork) await handshake('10.10.0.21', 27017, ca);
  const auth = endpoint(process.env.MONGO_ADMIN_URI, privateNetwork);
  const { MongoClient } = require(require.resolve('mongodb', { paths: [fileURLToPath(new URL('../../dimabot/', import.meta.url))] }));
  const client = new MongoClient('mongodb://' + address, {
    auth, authSource: 'admin', tls: !privateNetwork, ca, directConnection: true, replicaSet: 'rs0',
    connectTimeoutMS: 4000, serverSelectionTimeoutMS: 6000, socketTimeoutMS,
  });
  try {
    identity(await client.db('admin').command({ hello: 1 }));
    return client;
  } catch (error) {
    await client.close();
    throw error;
  }
}

async function main() {
  let phase = 'transport and authentication';
  let client;
  try {
    const args = process.argv.slice(2);
    const privateNetwork = args.length === 1 && args[0] === '--private-network';
    check(privateNetwork || !args.length, 'Unexpected arguments');
    client = await connectDestination(privateNetwork);
    phase = 'read-only topology, version and empty target';
    await inspect(client);
    console.log(privateNetwork ? 'Private route, no TLS.' : 'Verified TLS.', 'Confirmed rs0 primary, 9.0.8 and absent destination');
  } catch (error) {
    console.error('Destination preflight blocked at ' + phase, error instanceof PreflightError ? error.message : '');
    process.exitCode = 1;
  } finally { await client?.close(); }
}
if (process.argv[1] && pathToFileURL(resolve(process.argv[1])).href === import.meta.url) await main();
