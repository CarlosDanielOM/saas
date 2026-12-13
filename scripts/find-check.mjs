#!/usr/bin/env node
// Finds the release check for a feature and prints the command that runs it.
//
//   scripts/find-check.mjs kokoro voice                   checks about a feature (words)
//   scripts/find-check.mjs dimabot/src/utils/tts_usage.ts checks that exercise a source file
//   scripts/find-check.mjs --changed                      checks for the files you changed (working tree vs HEAD)
//   scripts/find-check.mjs --all --target cron            every check of one target
//
// Options: --target <name> (only checks of that target), --run <run-id> (put a real run in the commands),
// --limit <n> (default 6), --json.
//
// Each result says where its command comes from, most trustworthy first:
//   last verify   the options saas-ops recorded the last time this exact file passed on that target
//   header        the command written in the check's own header comment
//   guessed       worked out from the code and the fixtures folder: confirm it in the header before relying on it
// Nothing is stored: the answer is computed from ops/checks and the saas-ops receipts each time.
//
// New checks: start the file with one line saying what it proves, then the command, for example
//   // verify: scripts/saas-ops verify api-<run> --dependency mongo --test-env ops/checks/x-fixtures/test-env.json --check ops/checks/x.mjs
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const checksDir = path.join(root, 'ops/checks');
const WEB = ['site', 'admin', 'docs'];
const TARGETS = ['api', 'bot', 'cron', 'embeddings', ...WEB, 'dimafx-server', 'dimadb', 'analytics', 'hoststats', 'growth'];
/** Which targets a changed file can affect, by its top folder. */
const PROJECT_TARGETS = {
  dimabot: ['api', 'bot', 'cron', 'embeddings'], dimasite: ['site'], admin: ['admin'], dimadocs: ['docs'],
  dimafx: ['dimafx-server'], dimadb: ['dimadb'], 'dima-analytics': ['analytics'], 'dima-hoststats': ['hoststats'], 'dima-growth': ['growth'],
};
/** The supplied smoke check of a target: the fallback when no check covers a change. */
const BASELINE = { site: 'web.py', admin: 'web.py', docs: 'web.py', dimadb: 'dimadb.mjs', 'dimafx-server': 'dimafx-server.mjs', hoststats: 'hoststats.mjs' };

const args = process.argv.slice(2);
function stop(message, code = 2) { console.error(message); process.exit(code); }
const flag = (name) => { const at = args.indexOf(name); if (at < 0) return false; args.splice(at, 1); return true; };
const option = (name) => {
  const at = args.indexOf(name);
  if (at < 0) return null;
  const [, value] = args.splice(at, 2);
  if (!value || value.startsWith('--')) stop(`${name} needs a value`);
  return value;
};
const wantsHelp = flag('--help') || flag('-h');
if (wantsHelp || !args.length) {
  console.log(fs.readFileSync(fileURLToPath(import.meta.url), 'utf8').split('\n').slice(1, 19).map((line) => line.replace(/^\/\/ ?/, '')).join('\n'));
  process.exit(wantsHelp ? 0 : 2);
}
const changed = flag('--changed');
const all = flag('--all');
const json = flag('--json');
const onlyTarget = option('--target');
const run = option('--run');
const limit = Number(option('--limit') || 6);
if (onlyTarget && !TARGETS.includes(onlyTarget)) stop(`Unknown target ${onlyTarget}. Targets: ${TARGETS.join(', ')}`);
if (!Number.isInteger(limit) || limit < 1) stop('--limit needs a whole number above 0');
const unknown = args.find((value) => value.startsWith('--'));
if (unknown) stop(`Unknown option ${unknown}. See --help.`);
const runTarget = run ? TARGETS.find((target) => new RegExp(`^${target}-[0-9a-f]{12}$`).test(run)) : null;
if (run && !runTarget) stop(`--run expects a saas-ops run such as api-0123456789ab (a target and twelve hex characters); got ${run}`);
if (run && onlyTarget && onlyTarget !== runTarget) stop(`--run ${run} is a ${runTarget} run, but --target says ${onlyTarget}`);
const wantedTarget = runTarget || onlyTarget; // a run only fits checks of its own target

// ---------- What saas-ops remembers about past verifies ----------
const state = path.join(os.homedir(), '.local/state/saas-ops', createHash('sha256').update(root).digest('hex').slice(0, 16));
const byName = new Map(); // "check path|target" -> newest passed verify that recorded its options
const byDigest = new Map(); // content hash -> { targets, last }
if (fs.existsSync(state)) {
  for (const entry of fs.readdirSync(state, { withFileTypes: true })) {
    if (!entry.isDirectory()) continue;
    let receipt;
    try { receipt = JSON.parse(fs.readFileSync(path.join(state, entry.name, 'receipt.json'), 'utf8')); } catch { continue; }
    if (!receipt.check_digest || !TARGETS.includes(receipt.target)) continue;
    // Older receipts have no result field. `cleaned` alone proves nothing (cleanup also follows a failed verify).
    const passed = receipt.check ? receipt.check.passed === true
      : ['verified', 'deployed', 'rolled-back'].includes(receipt.status) || (receipt.status === 'cleaned' && Boolean(receipt.deployed_at));
    const at = receipt.check?.started_at || receipt.deployed_at || Math.floor(fs.statSync(path.join(state, entry.name, 'receipt.json')).mtimeMs / 1000);
    if (!passed) continue;
    if (receipt.check?.file) {
      const key = `${receipt.check.file}|${receipt.target}`;
      const known = byName.get(key);
      if (!known || at > known.at) byName.set(key, { ...receipt.check, target: receipt.target, at, digest: receipt.check_digest });
    }
    const seen = byDigest.get(receipt.check_digest) || { targets: new Set(), at: 0 };
    seen.targets.add(receipt.target);
    seen.at = Math.max(seen.at, at);
    byDigest.set(receipt.check_digest, seen);
  }
}

// ---------- Reading every check ----------
const count = (text, term) => text.split(term).length - 1;
const fixtureDirs = fs.readdirSync(checksDir, { withFileTypes: true }).filter((entry) => entry.isDirectory() && entry.name.endsWith('-fixtures')).map((entry) => entry.name);
const commentText = (line) => line.replace(/^\s*(\/\/|#|\*|\/\*+|"""|''')\s?/, '').replace(/\s*(\*\/|"""|''')\s*$/, '');
const isComment = (line) => /^\s*(\/\/|#(?!!)|\*|\/\*|"""|''')/.test(line);

function readCheck(name) {
  const file = path.join(checksDir, name);
  const bytes = fs.readFileSync(file);
  const text = bytes.toString('utf8');
  const lines = text.split('\n');
  // Header: the comment block at the top (after a shebang). Python docstrings count.
  const header = [];
  let inDoc = false;
  for (const line of lines.slice(lines[0]?.startsWith('#!') ? 1 : 0)) {
    const quotes = (line.match(/"""|'''/g) || []).length;
    if (inDoc) { header.push(commentText(line)); if (quotes) inDoc = false; continue; }
    if (/^\s*("""|''')/.test(line)) { header.push(commentText(line)); inDoc = quotes === 1; continue; }
    if (isComment(line)) header.push(commentText(line));
    else if (line.trim() && header.length) break;
    else if (line.trim()) break;
  }
  // What it proves: the header up to the first command, usage or environment note.
  const purpose = header.filter((line) => !/^\s*verify:/i.test(line)).join(' ').replace(/\s+/g, ' ')
    .split(/\s(?=(?:scripts\/)?saas-ops |Run(?:s)? (?:it )?(?:with|against|through)\b|Usage:|Env:|SAAS_[A-Z_]+=|Verify(?: with)?:)/)[0].trim();

  // Every command written in a comment, with its continuation lines. A header may give one per target
  // ("verify bot-<run> ... --test-env other.json"): `...` stands for the first command's dependencies.
  const per = new Map(); // target -> options
  let configOnly = false; // a check for `saas-ops config-apply` (a live configuration change), not for verify
  let configTarget = null;
  for (let i = 0; i < lines.length; i++) {
    if (!isComment(lines[i]) && i >= header.length + 2) continue;
    const apply = /saas-ops config-apply\s+(?:([a-z-]+?)-(?:<|RUN|ID|[0-9a-f]{12})|RUN|<)/i.exec(lines[i]);
    if (apply) { configOnly = true; configTarget ||= TARGETS.includes(apply[1]) ? apply[1] : null; }
    if (!/saas-ops verify\s+[`<\w|-]/.test(lines[i])) continue;
    let command = commentText(lines[i]);
    // The command continues on the next comment line after a trailing backslash, or when that line starts with an option.
    while (i + 1 < lines.length && isComment(lines[i + 1]) && (/\\\s*$/.test(command) || /^\s*--[a-z]/.test(commentText(lines[i + 1])))) {
      command = `${command.replace(/\\\s*$/, '')} ${commentText(lines[++i]).trim()}`;
    }
    command = command.slice(command.indexOf('saas-ops verify')).replace(/[`'"]+/g, '').replace(/\s+/g, ' ').trim();
    const target = /^saas-ops verify <?((?:[a-z-]+\|)*[a-z-]+?)>?[-\s](?:<|RUN|ID|\$|[0-9a-f]{12}|\.\.\.)/i.exec(command)?.[1];
    const named = /--check\s+(\S+)/.exec(command)?.[1];
    if (!target || !target.split('|').every((part) => TARGETS.includes(part))) continue;
    if (named && path.basename(named) !== name) continue; // a suite's header may list its members' commands
    const first = per.values().next().value;
    const dependencies = [...command.matchAll(/--dependency\s+(mongo|redis|postgres)/g)].map((match) => match[1]);
    const options = {
      dependencies: dependencies.length || !/ \.\.\. /.test(command) || !first ? dependencies : first.dependencies,
      fixtures: /--fixtures\s+(\S+)/.exec(command)?.[1] || null,
      testEnv: /--test-env\s+(\S+)/.exec(command)?.[1] || null,
    };
    for (const part of target.split('|')) if (!per.has(part)) per.set(part, options);
  }
  const stated = per.size ? { targets: [...per.keys()], per, ...per.values().next().value } : null;
  if (stated) configOnly = false;
  // Read-only checks that run inside a deployed container or against a real provider: not for `verify`.
  const liveOnly = !stated && !configOnly && (/-live\.(?:mjs|py|sh)$/.test(name) || /docker exec\b[^\n]*\bdima-/.test(header.join('\n')));

  // Targets, from the strongest evidence to the weakest.
  const digest = createHash('sha256').update(bytes).digest('hex');
  const history = byDigest.get(digest);
  const compared = [...text.matchAll(/SAAS_TARGET\s*(?:===?|!==?|,)\s*['"]([a-z-]+)['"]/g)].map((match) => match[1]).filter((target) => TARGETS.includes(target));
  const web = /SAAS_PREVIEW_URL|lib\/browser-kit/.test(text);
  // What the name and the code alone say: the weakest evidence, always labelled a guess. dimabot's api, bot and
  // cron share their code, and a check that branches on SAAS_TARGET rarely names every target it supports, so
  // without a name such as x-api.mjs the honest answer is "one of the three".
  const adminName = /^(?:admin|observability)-|-admin(?:-browser|-suite)?\./.test(name);
  const docsName = /^docs[-_]|-docs\./.test(name);
  const siteCode = /dimasite\.session|\/mocks\/dev\//.test(text);
  const flavour = adminName ? 'admin' : docsName ? 'docs' : /dima-admin\./.test(text) && !siteCode ? 'admin' : /starlight/.test(text) && !siteCode ? 'docs' : 'site';
  const webName = /-(?:browser|site|web|ui)(?:-suite)?\.(?:mjs|py|sh)$/.test(name) || /-admin(?:-browser|-suite)?\./.test(name) || adminName && /-(?:browser|suite)\./.test(name)
    || docsName || /-suite\./.test(name) && /browser/.test(text) && !/\bdist\//.test(text);
  const webCode = web || (/playwright|browser-kit|-(?:browser|site|web)\.(?:mjs|sh)/.test(text) && !/\bdist\//.test(text));
  const project = /^growth\./.test(name) ? 'growth' : /^analytics-/.test(name) ? 'analytics' : /^dimafx-server/.test(name) ? 'dimafx-server' : /^hoststats/.test(name) ? 'hoststats'
    : /^dimadb/.test(name) ? 'dimadb' : /^embeddings/.test(name) ? 'embeddings' : null;
  const suffix = /-(api|bot|cron)(?:-[a-z0-9]+)?\.(?:mjs|py|sh)$/.exec(name)?.[1] || (/-worker\./.test(name) ? 'cron' : null);
  const fromCode = name === 'web.py' ? [...WEB] : suffix ? [suffix] : webName || (webCode && !project) ? [flavour] : project ? [project]
    : /\bdist\/|MONGO_URI|SAAS_TARGET|\/app\//.test(text) ? ['api', 'bot', 'cron'] : [];
  let targets;
  let targetsFrom;
  if (configOnly) { targets = configTarget ? [configTarget] : []; targetsFrom = configTarget ? 'header' : 'unknown'; }
  else if (history) {
    // Past verifies prove some targets; they never rule out the others the header or the name gives.
    // The header's list wins; without one, the name's guess is added only when it agrees with what passed.
    const more = stated ? stated.targets : [...history.targets].every((target) => fromCode.includes(target)) ? fromCode : [];
    targets = [...new Set([...history.targets, ...more])];
    targetsFrom = 'past verifies';
  } else if (stated) { targets = stated.targets; targetsFrom = 'header'; }
  else { targets = fromCode; targetsFrom = fromCode.length ? 'code' : 'unknown'; }

  // Options for a container check: the fixtures folder and its test-env file say most of it.
  const mentioned = fixtureDirs.filter((dir) => text.includes(dir));
  const stem = name.replace(/\.(mjs|py|sh)$/, '');
  const folder = (fs.existsSync(path.join(checksDir, `${stem}-fixtures`)) && `${stem}-fixtures`)
    || mentioned.sort((a, b) => count(text, b) - count(text, a) || b.length - a.length)[0]
    || fixtureDirs.filter((dir) => stem.startsWith(dir.replace(/-fixtures$/, ''))).sort((a, b) => b.length - a.length)[0] || null;
  let guessed = { dependencies: [], fixtures: null, testEnv: null };
  if (!web) {
    const envName = /([\w.-]*(?:test-env|env)[\w.-]*\.json)/.exec(text)?.[1];
    const envFile = [folder && envName && path.join(folder, path.basename(envName)), folder && path.join(folder, 'test-env.json'), `${stem}.test-env.json`, `${stem}-env.json`]
      .filter(Boolean).find((candidate) => fs.existsSync(path.join(checksDir, candidate))) || null;
    const envText = envFile ? fs.readFileSync(path.join(checksDir, envFile), 'utf8') : '';
    const both = `${text}\n${envText}`;
    guessed = {
      dependencies: [['mongo', /mongodb:\/\/mongo\b|["'@/]mongo:27017/], ['redis', /redis:\/\/redis\b|["'@/]redis:6379|_HOST["']?\s*[:=]\s*["']redis["']/], ['postgres', /@postgres[:/]|["']postgres["']\s*[,}]|postgres:5432/]]
        .filter(([, pattern]) => pattern.test(both)).map(([dependency]) => dependency),
      // The folder is copied to /tmp/saas-fixtures when the check reads it there or it holds more than the settings file.
      fixtures: folder && (/saas-fixtures/.test(text) || fs.readdirSync(path.join(checksDir, folder)).some((entry) => !/env.*\.json$/.test(entry)))
        ? `ops/checks/${folder}` : null,
      testEnv: envFile ? `ops/checks/${envFile}` : null,
    };
  }
  return { name, file: `ops/checks/${name}`, text, header: header.join('\n'), purpose, stated, guessed, targets, targetsFrom, web, digest, history, fromCode,
    configOnly, liveOnly, mentioned,
    browser: /playwright|browser-kit/.test(text) };
}

const checks = fs.readdirSync(checksDir).filter((name) => /\.(mjs|py|sh)$/.test(name)).sort().map(readCheck);

// ---------- The command for one check ----------
const quote = (value) => (/^[\w@%+=:,./<>|-]+$/.test(value) ? value : `'${value.replace(/'/g, `'\\''`)}'`);
function command(check) {
  if (check.configOnly) {
    // Never print something runnable here: config-apply replaces the live container before it runs the check.
    return { line: null, source: 'not a test: this check runs during `saas-ops config-apply`, which changes the live service\'s configuration (ops/README.md, "Configuration changes")' };
  }
  if (check.liveOnly) {
    return { line: null, source: 'not a release check: it runs against a deployed container or a real provider, so `verify` cannot run it. Its header says how and when to run it' };
  }
  const website = check.targets.length > 0 && check.targets.every((target) => WEB.includes(target));
  // The one target the command is for, when that is known.
  let one = wantedTarget && check.targets.includes(wantedTarget) ? wantedTarget : check.targets.length === 1 ? check.targets[0] : null;
  const there = (file) => !file || fs.existsSync(path.resolve(root, file));
  const recorded = check.targets.map((target) => byName.get(`${check.file}|${target}`))
    .filter((entry) => entry && entry.digest === check.digest && there(entry.fixtures) && there(entry.test_env));
  const last = one ? recorded.find((entry) => entry.target === one) : recorded.sort((a, b) => b.at - a.at)[0];
  const proven = check.history ? [...check.history.targets] : [];
  let source;
  let options;
  let note = '';
  if (last) {
    one = last.target;
    source = `last verify (${day(last.at)}, passed in ${last.seconds} s on ${last.target})`;
    options = { dependencies: last.dependencies || [], fixtures: last.fixtures, testEnv: last.test_env };
    if (check.targets.length > 1) note = `other targets (${check.targets.filter((target) => target !== one).join(', ')}) may need other options: pass --target`;
  } else if (check.stated && (!one || check.stated.per.has(one))) {
    source = 'header';
    options = one ? check.stated.per.get(one) : check.stated;
    const distinct = new Set([...check.stated.per.values()].map((entry) => JSON.stringify(entry)));
    if (!one && distinct.size > 1) { one = check.stated.targets[0]; note = `the header gives other options for ${check.stated.targets.slice(1).join(', ')}: pass --target`; }
  } else {
    // A settings file named for the target (x-fixtures/cron-env.json) beats the folder's default one.
    const own = one ? check.mentioned.map((folder) => [folder, fs.readdirSync(path.join(checksDir, folder)).find((entry) => entry.includes(one) && /env.*\.json$/.test(entry) && check.text.includes(entry))]).find(([, entry]) => entry) : null;
    const guessed = own ? { ...check.guessed, testEnv: `ops/checks/${own[0]}/${own[1]}`, fixtures: `ops/checks/${own[0]}` } : check.guessed;
    const nothing = website || !(guessed.dependencies.length || guessed.fixtures || guessed.testEnv);
    source = check.targetsFrom === 'unknown' ? 'guessed: the target is unknown, read the check'
      : nothing && check.targetsFrom === 'past verifies' ? 'target from past verifies; no options found in the code'
        : nothing && website ? `guessed (website checks take no options; target from ${check.targetsFrom === 'code' ? 'the name and the code' : check.targetsFrom})`
          : `guessed from ${check.targetsFrom === 'past verifies' ? 'past verifies' : check.targetsFrom === 'header' ? 'the header' : 'the code'} and the fixtures folder: confirm it in the check`;
    options = website ? { dependencies: [], fixtures: null, testEnv: null } : guessed;
    if (!one && proven.length === 1 && !website) { one = proven[0]; note = `passed there before; for ${check.targets.filter((target) => target !== one).join(', ')} pass --target`; }
    else if (!one && check.targets.length > 1 && !website) note = 'options can differ per target: pass --target';
  }
  const targets = check.targets.length ? check.targets : ['<target>'];
  const chosen = one ? (run && one === runTarget ? run : `${one}-<run>`) : targets.length === 1 ? `${targets[0]}-<run>` : `<${targets.join('|')}>-<run>`;
  const parts = ['scripts/saas-ops verify', chosen, ...options.dependencies.map((dependency) => `--dependency ${dependency}`)];
  if (options.testEnv) parts.push(`--test-env ${quote(options.testEnv)}`);
  if (options.fixtures) parts.push(`--fixtures ${quote(options.fixtures)}`);
  parts.push(`--check ${quote(check.file)}`);
  return { line: parts.join(' '), source: note ? `${source}; ${note}` : source };
}
function day(seconds) { return seconds ? new Date(seconds * 1000).toISOString().slice(0, 10) : 'date unknown'; }

// ---------- Choosing ----------
const words = (value) => value.toLowerCase().split(/[^a-z0-9]+/).filter((word) => word.length > 1);
function scoreWords(check, terms) {
  const name = check.name.toLowerCase();
  const purpose = check.purpose.toLowerCase();
  const header = check.header.toLowerCase();
  const body = check.text.toLowerCase();
  let score = 0;
  let matched = 0;
  let described = 0; // words found in the name or the header: code alone ("import", "page") is not a match
  for (const term of terms) {
    const said = (words(name).includes(term) ? 14 : name.includes(term) ? 9 : 0) + (purpose.includes(term) ? 5 : header.includes(term) ? 3 : 0);
    const points = said + Math.min(count(body, term), 6) * 0.5;
    if (said) described++;
    if (points) matched++;
    score += points;
  }
  if (!described) return 0;
  return score * (matched / terms.length) ** 2 * (described / terms.length); // a check about every word beats one that repeats a single word
}
const GENERIC = new Set(['index', 'types', 'utils', 'constants', 'helpers', 'styles', 'main', 'app', 'config', 'component', 'service', 'schema', 'routes', 'handler', 'test',
  'package', 'tsconfig', 'page', 'class', 'command', 'worker', 'html', 'spec', 'verify']);
/** How strongly a check exercises one source file: its path, its compiled path, then its distinctive name. */
function scoreFile(check, source) {
  const [project, ...rest] = source.split('/');
  const inside = rest.join('/');
  const affected = PROJECT_TARGETS[project];
  if (affected && check.targets.length && !check.targets.some((target) => affected.includes(target))) return 0;
  const noExt = inside.replace(/\.(test\.)?[a-z]+$/, '');
  const base = path.basename(noExt);
  let score = 0;
  if (check.text.includes(noExt)) score += 30;
  if (check.text.includes(noExt.replace(/^src\//, 'dist/'))) score += 30;
  const stems = [base, ...base.split('.')].filter((part) => part.length > 3 && !GENERIC.has(part));
  const folder = path.basename(path.dirname(noExt));
  if ((GENERIC.has(base) || !stems.length) && folder.length > 3 && !GENERIC.has(folder)) stems.push(folder);
  for (const stem of new Set(stems)) {
    const pattern = new RegExp(`(?<![a-z0-9])${stem.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}(?![a-z0-9])`, 'gi');
    const hits = (check.text.match(pattern) || []).length;
    if (hits) score += 8 + Math.min(hits, 6);
    if (/^[a-z0-9-]+$/.test(stem) && check.text.includes(`app-${stem.replace(/\.component$/, '')}`)) score += 6; // Angular selector
    if (words(check.name).join('-').includes(stem.toLowerCase().replace(/[_.]/g, '-'))) score += 6;
  }
  return score;
}

const git = (...argv) => execFileSync('git', ['-C', root, ...argv], { encoding: 'utf8' }).split('\0').filter(Boolean);
let sources = [];
const terms = [];
for (const value of args) {
  const found = [path.resolve(value), path.resolve(root, value)].find((candidate) => fs.existsSync(candidate) && candidate.startsWith(root + path.sep));
  if (found && fs.statSync(found).isFile()) sources.push(path.relative(root, found));
  else terms.push(...words(value));
}
if (changed) {
  sources.push(...git('diff', '--name-only', '-z', 'HEAD'), ...git('ls-files', '--others', '--exclude-standard', '-z'));
  sources = [...new Set(sources)].filter((file) => PROJECT_TARGETS[file.split('/')[0]] && (file.startsWith('dimadocs/src/') || !/\.md$/.test(file)) && !/\.lock$/.test(file)
    && !/(^|\/)(package(-lock)?|tsconfig[\w.]*)\.json$/.test(file));
  if (!sources.length && !terms.length) stop('No changed files in a project that ships (changes under ops/, scripts/ or guides have no release check).', 0);
}
if (!all && !sources.length && !terms.length) stop('Give words, a source file, --changed or --all. See --help.');

const pool = checks.filter((check) => !wantedTarget || check.targets.includes(wantedTarget));
let results;
let uncovered = [];
if (all) results = pool.map((check) => ({ check, score: 0 }));
else {
  const scores = new Map();
  for (const source of sources) {
    let any = false;
    for (const check of pool) {
      const points = scoreFile(check, source);
      if (!points) continue;
      any = true;
      const entry = scores.get(check) || { check, score: 0, files: [] };
      entry.score += points;
      entry.files.push(source);
      scores.set(check, entry);
    }
    if (!any) uncovered.push(source);
  }
  if (terms.length) for (const check of pool) {
    const points = scoreWords(check, terms);
    if (!points && !sources.length) continue;
    const entry = scores.get(check) || (points ? { check, score: 0, files: [] } : null);
    if (entry) { entry.score += points; scores.set(check, entry); }
  }
  for (const entry of scores.values()) if (entry.check.configOnly || entry.check.liveOnly) entry.score *= 0.25; // not a release check: after every real one
  results = [...scores.values()].filter((entry) => entry.score > 0).sort((a, b) => b.score - a.score || a.check.name.localeCompare(b.check.name));
}
const shown = all ? results : results.slice(0, limit);

// ---------- Output ----------
/** Ends the script once everything is printed, letting piped output drain first. */
function finish() { process.stdout.write('', () => process.exit()); throw FINISHED; }
const FINISHED = Symbol('finished');
process.on('uncaughtException', (error) => { if (error !== FINISHED) { console.error(error); process.exit(1); } });
const describe = ({ check, score, files }) => {
  const { line, source } = command(check);
  return {
    check: check.file, targets: check.targets, targetsFrom: check.targetsFrom, kind: check.browser ? 'browser' : check.web || (check.targets.length > 0 && check.targets.every((target) => WEB.includes(target))) ? 'website' : 'container',
    purpose: check.purpose.slice(0, 260), command: line, commandFrom: source, lastPassed: check.history ? day(check.history.at) : null,
    ...(files?.length ? { covers: [...new Set(files)] } : {}), ...(all ? {} : { score: Math.round(score) }),
  };
};
const baselineFor = (file) => {
  const targets = PROJECT_TARGETS[file.split('/')[0]] || [];
  return targets.map((target) => (BASELINE[target] ? `scripts/saas-ops verify ${target}-<run> --check ops/checks/${BASELINE[target]}` : null)).filter(Boolean);
};
if (json) {
  console.log(JSON.stringify({ results: shown.map(describe), uncovered: uncovered.map((file) => ({ file, baseline: baselineFor(file) })) }, null, 2));
  process.exitCode = shown.length || all ? 0 : 1; // not process.exit: it would cut piped output short
  finish();
}
if (all) {
  for (const { check } of shown) console.log(`${check.file}  [${check.targets.join('|') || '?'}]`);
  console.log(`\n${shown.length} checks${wantedTarget ? ` for ${wantedTarget}` : ''}.`);
  finish();
}
if (!shown.length) console.log(`No check matches ${[...terms, ...sources].join(', ')}${wantedTarget ? ` for target ${wantedTarget}` : ''}.`);
shown.forEach((entry, index) => {
  const info = describe(entry);
  console.log(`${index + 1}. ${info.check}  [${info.targets.join('|') || 'target unknown'}]  ${info.kind}${info.lastPassed ? ` · this file is unchanged since it passed on ${info.lastPassed}` : ''}`);
  if (info.purpose) console.log(`   ${info.purpose}${entry.check.purpose.length > 260 ? '…' : ''}`);
  if (info.covers) console.log(`   mentions: ${info.covers.slice(0, 4).join(', ')}${info.covers.length > 4 ? ` and ${info.covers.length - 4} more` : ''}`);
  if (info.command) console.log(`   ${info.command}`);
  console.log(`   command from: ${info.commandFrom}`);
});
if (results.length > shown.length) console.log(`\n${results.length - shown.length} more match less well (--limit ${Math.min(results.length, limit * 3)} shows more).`);
if (uncovered.length) {
  console.log(`\nNo check mentions ${uncovered.length === 1 ? 'this file' : 'these files'}:`);
  for (const file of uncovered.slice(0, 12)) {
    const baseline = baselineFor(file);
    console.log(`  ${file}${baseline.length ? `\n    baseline smoke check: ${baseline.join(' ; ')}` : ''}`);
  }
  if (uncovered.length > 12) console.log(`  … and ${uncovered.length - 12} more`);
  console.log('  Search by feature words too: a check can cover a file without naming it. A baseline check proves the service starts, not that the change works.');
}
if (sources.some((file) => file.startsWith('dimabot/src/'))) console.log(`\nUnit tests for the same files: scripts/unit-tests.mjs ${changed ? '--changed' : sources.filter((file) => file.startsWith('dimabot/src/')).slice(0, 3).join(' ')}`);
process.exitCode = shown.length ? 0 : 1;
