#!/usr/bin/env node
// Writes a Playwright storage-state file that logs the owner in on a preview or candidate served from this
// machine, for tools that take a file (`browser.newContext({ storageState })`, Playwright MCP `--storage-state`).
//
//   node scripts/owner-session.mjs http://127.0.0.1:4201            dimasite preview on port 4201
//   node scripts/owner-session.mjs http://127.0.0.1:4301 --admin    admin preview
//   node scripts/owner-session.mjs --check                          only say whether the login works
//
// The file goes to tmp/owner-session/ (git-ignored, mode 600) and holds the owner's live Twitch token:
// delete it when you are done, never copy it elsewhere and never print it. How it works and the rules:
// ops/checks/lib/owner-session.mjs.
import { chmod, mkdir, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { ownerSession, ownerStorageState } from '../ops/checks/lib/owner-session.mjs';

const args = process.argv.slice(2);
const site = args.includes('--admin') ? 'admin' : 'site';
const origin = args.find((arg) => !arg.startsWith('--'));

try {
  if (args.includes('--check')) {
    const { twitchUser } = await ownerSession();
    console.log(`Owner login works: ${twitchUser.login} (${twitchUser.id}).`);
  } else {
    if (!origin) throw new Error('usage: node scripts/owner-session.mjs <http://127.0.0.1:PORT> [--admin] | --check');
    const state = await ownerStorageState(origin, site);
    const dir = path.join(path.dirname(fileURLToPath(import.meta.url)), '..', 'tmp', 'owner-session');
    await mkdir(dir, { recursive: true, mode: 0o700 });
    const file = path.join(dir, `${site}-${new URL(origin).port || 'default'}.json`);
    await writeFile(file, '', { mode: 0o600 });
    await chmod(file, 0o600); // an older file keeps its mode otherwise
    await writeFile(file, JSON.stringify(state));
    console.log(`Wrote ${path.resolve(file)} (${site}, ${state.origins[0].origin}). It holds the owner's live session: delete it when done.`);
  }
} catch (error) {
  console.error(`owner-session: ${error.message}`);
  process.exit(1);
}
