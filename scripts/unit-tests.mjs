#!/usr/bin/env node
// Runs dimabot's unit tests (dimabot/src/**/*.test.ts) from the working tree.
//
//   scripts/unit-tests.mjs --changed          tests for the files you changed (working tree vs HEAD); exits 3 when
//                                             backend files changed and no test covers them (that is not a pass)
//   scripts/unit-tests.mjs tts_usage polar    test files whose path contains any of these words
//   scripts/unit-tests.mjs dimabot/src/utils/tts_usage.ts     the tests of one source file, a test file, or a folder
//   scripts/unit-tests.mjs                    everything (about 4 minutes; a heavy job)
//   (the same through npm: `cd dimabot && npm test -- --changed`)
//
// Options: --since <commit> (with --changed: also files changed since that commit), --deep (with --changed or a
// source file: follow importers of importers, not only direct ones), --list (print the chosen files and stop),
// --verbose (print every test, not only failures), --image <id> (another dimabot image).
//
// The tests run in a throwaway container made from the image the live API runs (its node_modules match
// production), with no network, read-only source folders and no production environment: `dimabot/.env` is never
// mounted or read, so a test cannot reach a database, Twitch, Polar or a model provider. This is not a release
// check: a release is still verified with `scripts/saas-ops verify`.
import { execFileSync, spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const src = path.join(root, 'dimabot/src');
const SMALL = 25; // up to this many files is a quick run with a smaller cap

const args = process.argv.slice(2);
const flag = (name) => { const at = args.indexOf(name); if (at < 0) return false; args.splice(at, 1); return true; };
const option = (name) => {
  const at = args.indexOf(name);
  if (at < 0) return null;
  const [, value] = args.splice(at, 2);
  if (!value || value.startsWith('--')) stop(`${name} needs a value`);
  return value;
};
function stop(message, code = 2) { console.error(message); process.exit(code); }

if (flag('--help') || flag('-h')) {
  console.log(fs.readFileSync(fileURLToPath(import.meta.url), 'utf8').split('\n').slice(1, 18).map((line) => line.replace(/^\/\/ ?/, '')).join('\n'));
  process.exit(0);
}
const changed = flag('--changed');
const deep = flag('--deep');
const listOnly = flag('--list');
const verbose = flag('--verbose');
const since = option('--since');
const imageOption = option('--image');
const unknown = args.find((value) => value.startsWith('--'));
if (unknown) stop(`Unknown option ${unknown}. See --help.`);
if (since && !changed) stop('--since goes with --changed');

// ---------- Choosing test files ----------
const walk = (dir) => fs.readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
  const full = path.join(dir, entry.name);
  return entry.isDirectory() ? (entry.name === 'node_modules' ? [] : walk(full)) : [full];
});
const sources = walk(src).filter((file) => /\.tsx?$/.test(file) && !file.endsWith('.d.ts'));
const isTest = (file) => file.endsWith('.test.ts');
const allTests = sources.filter(isTest).sort();
const rel = (file) => path.relative(root, file);

/**
 * file -> the files it depends on: what it imports, mocks or loads on demand, and what it reads by path
 * (`new URL('./x.ts', import.meta.url)`, or in a test a path string such as '../../../dimasite/src/…').
 */
function imports(file) {
  const text = fs.readFileSync(file, 'utf8');
  const found = new Set();
  const add = (base, spec, keepMissing) => {
    const target = path.resolve(base, spec);
    const bare = target.replace(/\.(js|mjs|jsx|tsx?)$/, '');
    const hit = [`${bare}.ts`, `${bare}.tsx`, path.join(bare, 'index.ts'), target].find((candidate) => known.has(candidate));
    if (hit) found.add(hit);
    else if (fs.existsSync(target) && fs.statSync(target).isFile()) found.add(target); // a file outside dimabot/src that a test reads
    else if (keepMissing) found.add(`${bare}.ts`); // perhaps deleted in this change: a removed file still selects its importers
  };
  const here = path.dirname(file);
  for (const match of text.matchAll(/(?:\bfrom\s*|\bimport\s*\(\s*|\bimport\s+|\bmock\.module\(\s*|\brequire\(\s*|\bnew URL\(\s*)(['"`])(\.{1,2}\/[^'"`]+)\1/g)) add(here, match[2], true);
  if (isTest(file)) {
    for (const match of text.matchAll(/(['"`])((?:\.{1,2}\/)+[\w@.\/-]+\.\w+)\1/g)) {
      add(here, match[2], false);
      add(path.join(root, 'dimabot'), match[2], false); // tests run with dimabot/ as the working directory
    }
  }
  found.delete(file);
  return found;
}
const known = new Set(sources);
let importers = null;
/** Tests that cover these files: the test beside each one, and tests that import or read it (or, with --deep, reach it). */
function testsFor(files) {
  if (!importers) {
    importers = new Map();
    for (const file of sources) for (const target of imports(file)) {
      if (!importers.has(target)) importers.set(target, new Set());
      importers.get(target).add(file);
    }
  }
  const chosen = new Set();
  const seen = new Set(files);
  let wave = [...files];
  for (let depth = 0; wave.length && (deep || depth < 1); depth++) {
    const next = [];
    for (const file of wave) for (const importer of importers.get(file) || []) {
      if (isTest(importer)) chosen.add(importer);
      else if (!seen.has(importer)) { seen.add(importer); next.push(importer); }
    }
    wave = next;
  }
  for (const file of files) {
    if (isTest(file)) { if (known.has(file)) chosen.add(file); continue; }
    const beside = file.replace(/\.tsx?$/, '.test.ts');
    if (known.has(beside)) chosen.add(beside);
  }
  return chosen;
}

const git = (...argv) => execFileSync('git', ['-C', root, ...argv], { encoding: 'utf8' }).split('\0').filter(Boolean);
let selected = new Set();
let reason = `all ${allTests.length} test files`;
let backendChanged = 0;
if (changed) {
  // Every changed file counts, wherever it is: some backend tests read frontend or ops files.
  const names = new Set([
    ...git('diff', '--name-only', '-z', 'HEAD'),
    ...git('ls-files', '--others', '--exclude-standard', '-z'),
    ...(since ? git('diff', '--name-only', '-z', since, 'HEAD') : []),
  ]);
  if (!names.size) stop('Nothing has changed. Run without --changed for everything, or name files or words.', 0);
  const files = [...names].map((name) => path.join(root, name));
  backendChanged = files.filter((file) => file.startsWith(src + path.sep) && /\.tsx?$/.test(file)).length;
  selected = testsFor(files);
  reason = `tests for ${names.size} changed file${names.size === 1 ? '' : 's'}${since ? ` (since ${since})` : ''}`;
}
for (const value of args) {
  const asPath = [path.resolve(value), path.resolve(root, value), path.resolve(root, 'dimabot', value)].find((candidate) => fs.existsSync(candidate));
  let matches = [];
  // A folder counts only inside dimabot/src: a word such as "admin" or "scripts" is also a folder name elsewhere.
  if (asPath && fs.statSync(asPath).isDirectory() && (asPath + path.sep).startsWith(src + path.sep)) matches = allTests.filter((file) => file.startsWith(asPath + path.sep));
  else if (asPath && fs.statSync(asPath).isFile() && !/[\\/]node_modules[\\/]/.test(asPath)) matches = [...testsFor([asPath])];
  if (!matches.length) matches = allTests.filter((file) => rel(file).toLowerCase().includes(value.toLowerCase()));
  if (!matches.length) stop(`Nothing matches "${value}": no test file path contains it, and it is not a source file or folder with tests.`);
  for (const file of matches) selected.add(file);
}
if (args.length) reason = changed ? `${reason} plus ${args.join(', ')}` : `test files for ${args.join(', ')}`;
const files = (changed || args.length ? [...selected] : allTests).sort();
if (!files.length) {
  if (!backendChanged) stop('No backend test imports or reads the changed files, and nothing under dimabot/src changed: nothing to run.', 0);
  stop(`No test covers the ${backendChanged} changed backend file${backendChanged === 1 ? '' : 's'} directly${deep ? ' or through importers' : ' (try --deep to follow importers of importers)'}. `
    + 'That is not a pass (exit 3): check the change another way.', 3);
}
if (listOnly) { console.log(files.map(rel).join('\n')); process.exit(0); }

// ---------- Host safety ----------
const small = files.length <= SMALL;
const limits = small ? { memory: 2, cpus: 2, concurrency: 2 } : { memory: 3, cpus: 4, concurrency: 4 };
const availableGb = Number(/MemAvailable:\s+(\d+)/.exec(fs.readFileSync('/proc/meminfo', 'utf8'))[1]) / 1048576;
const load = Number(fs.readFileSync('/proc/loadavg', 'utf8').split(' ')[0]);
// Owner's rule: the SaaS always keeps 3 GB available, so a job needs its own cap plus 3 GB.
if (load > 16) stop(`Host load is ${load}: the host is overloaded (Host resource safety rule 5). Try later.`);
if (availableGb < limits.memory + 3) stop(`Only ${availableGb.toFixed(1)} GB of memory is available; this run needs ${limits.memory + 3} GB (its ${limits.memory} GB cap plus the 3 GB the SaaS keeps). Try later or run fewer files.`);
const docker = (...argv) => execFileSync('docker', argv, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim();
if (!small) {
  // A large run is a heavy job: one at a time across agents (the fixed container name below also refuses a second one).
  if (load > 8) stop(`Host load is ${load}; a large run is a heavy job. Wait, or run fewer files (--changed).`);
  const running = docker('ps', '--filter', 'label=saas-unit-tests', '--format', '{{.Names}}');
  if (running) stop(`Another unit-test run is in progress (${running.split('\n').join(', ')}). One heavy job at a time.`);
  const heavy = execFileSync('ps', ['-eo', 'args'], { encoding: 'utf8' }).split('\n')
    .filter((line) => /saas_ops\.py (build|verify|preview)\b|\bng (build|serve)\b|\bastro (build|dev)\b|docker (buildx )?build\b/.test(line));
  if (heavy.length) stop(`Another heavy job is running (${heavy[0].trim().slice(0, 80)}). Wait for it, or run fewer files (--changed).`);
}

// ---------- The image ----------
let image = imageOption;
if (!image) {
  try { image = docker('inspect', '-f', '{{.Image}}', 'dima-server'); } catch {
    image = docker('images', 'saas-ops/api', '--format', '{{.ID}}').split('\n')[0];
  }
}
if (!image) stop('No dimabot image found: the dima-server container is not running and there is no saas-ops/api image. Pass --image <id>.');
try {
  const inImage = docker('run', '--rm', '--pull=never', '--network', 'none', '--entrypoint', 'sha256sum', image, '/app/package-lock.json').split(' ')[0];
  const local = execFileSync('sha256sum', [path.join(root, 'dimabot/package-lock.json')], { encoding: 'utf8' }).split(' ')[0];
  if (inImage !== local) {
    console.error('Warning: dimabot/package-lock.json differs from the image. The tests use the image\'s node_modules, so a new or '
      + 'upgraded dependency is not there yet: build a candidate (scripts/saas-ops build api) and pass its image with --image.');
  }
} catch (error) {
  stop(`Could not start a container from ${image}: ${String(error.stderr || error.message).trim()}`);
}

// ---------- Run ----------
// Docker refuses a second container with the same name, so two large runs cannot start together.
const name = small ? `saas-unit-tests-${process.pid}` : 'saas-unit-tests-large';
const logDir = path.join(root, 'tmp/unit-tests');
fs.mkdirSync(logDir, { recursive: true });
for (const old of fs.readdirSync(logDir).filter((entry) => entry.endsWith('.log')).sort().slice(0, -9)) fs.rmSync(path.join(logDir, old), { force: true });
const logFile = path.join(logDir, `${new Date().toISOString().replace(/[:.]/g, '-')}-${process.pid}.log`);
const log = fs.createWriteStream(logFile);
console.log(`Running ${files.length} test file${files.length === 1 ? '' : 's'} (${reason}) in ${image.replace('sha256:', '').slice(0, 12)}, `
  + `${limits.memory} GB / ${limits.cpus} CPUs${small ? '' : '; about 4 minutes'}.`);
const child = spawn('docker', [
  'run', '--rm', '--pull=never', '--name', name, '--label', 'saas-unit-tests=1', '--network', 'none',
  '--memory', `${limits.memory}g`, '--memory-swap', `${limits.memory}g`, '--cpus', String(limits.cpus), '--pids-limit', '512',
  '--security-opt', 'no-new-privileges', '--cap-drop', 'ALL',
  // A value so modules that insist on a secret at import can load. It signs nothing real.
  '-e', 'SECRET_KEY=unit-test-secret-key-not-real', '-e', 'NODE_ENV=test',
  // Hides the "module mocking is experimental" notice every test file prints.
  '-e', 'NODE_NO_WARNINGS=1',
  // Read-only and laid out as in the repository: some tests read fixtures from ../ops and ../dimasite/src.
  '-v', `${src}:/app/src:ro`, '-v', `${path.join(root, 'ops')}:/ops:ro`, '-v', `${path.join(root, 'dimasite/src')}:/dimasite/src:ro`,
  '--entrypoint', 'node', image,
  '--experimental-test-module-mocks', '--import', 'tsx', '--test', '--test-reporter=spec', `--test-concurrency=${limits.concurrency}`,
  ...files.map((file) => path.relative(path.join(root, 'dimabot'), file)),
], { stdio: ['ignore', 'pipe', 'pipe'] });

const started = Date.now();
const elapsed = () => { const s = Math.round((Date.now() - started) / 1000); return s >= 60 ? `${Math.floor(s / 60)}m${String(s % 60).padStart(2, '0')}s` : `${s}s`; };
const showAll = verbose || small;
let output = '';
let passed = 0;
let failed = 0;
const take = (chunk) => {
  const text = chunk.toString();
  output += text;
  log.write(text);
  if (showAll) process.stdout.write(text);
  passed += (text.match(/^\s*✔ /gm) || []).length;
  failed += (text.match(/^\s*✖ /gm) || []).length;
};
child.stdout.on('data', take);
child.stderr.on('data', take);
const beat = showAll ? null : setInterval(() => console.error(`  … ${passed} passed, ${failed} failed so far (${elapsed()})`), 30_000);
const timeout = setTimeout(() => { console.error('Timed out after 15 minutes; stopping the container.'); kill(); }, 15 * 60_000);
function kill() { try { execFileSync('docker', ['kill', name], { stdio: 'ignore' }); } catch { /* not started yet, or already gone */ } }
let interrupted = false;
for (const signal of ['SIGINT', 'SIGTERM', 'SIGHUP']) process.on(signal, () => {
  if (interrupted) return;
  interrupted = true;
  kill();
  // The container may not exist yet when the signal arrives during startup: try again before leaving.
  setTimeout(() => { kill(); process.exit(130); }, 4000);
});

child.on('close', (code) => {
  clearInterval(beat);
  clearTimeout(timeout);
  if (interrupted) return log.end(() => process.exit(130));
  if (/is already in use by container/.test(output)) { log.end(); stop('Another large unit-test run is in progress. One heavy job at a time.'); }
  const summaryAt = output.search(/^ℹ tests \d+/m);
  if (!showAll) console.log(summaryAt >= 0 ? output.slice(summaryAt).trimEnd() : output.trimEnd());
  const failing = [...new Set([...output.slice(Math.max(summaryAt, 0)).matchAll(/\bat (?:file:\/\/\/app\/)?(src\/[^\s:)]+\.test\.ts)/g)].map((match) => `dimabot/${match[1]}`))].sort();
  console.log('');
  if (code === 0) console.log(`Passed: ${files.length} test file${files.length === 1 ? '' : 's'} in ${elapsed()}.`);
  else {
    console.log(`FAILED (exit ${code}) after ${elapsed()}.${summaryAt < 0 ? ' The run ended before the summary: see the output above (out of memory shows as exit 137).' : ''}`);
    if (failing.length) console.log(`Failing files (${failing.length}):\n  ${failing.join('\n  ')}\nRun them again: scripts/unit-tests.mjs ${failing.join(' ')}`);
  }
  console.log(`Full output: ${rel(logFile)}`);
  // Let the log file and piped output finish before leaving.
  process.exitCode = code ?? 1;
  log.end();
});
