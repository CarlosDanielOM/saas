#!/usr/bin/env node
// Read-only pacing check for agents (AGENTS.md -> "Subagents and Reviews" -> "Quota and fast mode").
// Asks this host's Codex account for its GPT usage limits through a short `codex app-server`
// session (account/rateLimits/read), reads host load and memory, and prints which pacing,
// fast-mode and Astra review rules apply right now. It changes nothing.
import { spawn } from 'node:child_process';
import { loadavg } from 'node:os';
import { readFileSync } from 'node:fs';

const TIMEOUT_MS = 20_000;
const KILL_GRACE_MS = 2_000;
const STDERR_TAIL = 300;

function readGptLimits() {
  return new Promise((resolve) => {
    let child;
    try {
      child = spawn('codex', ['app-server'], { stdio: ['pipe', 'pipe', 'pipe'] });
    } catch (error) {
      resolve({ error: error.message });
      return;
    }
    let buffer = '';
    let stderrTail = '';
    let settled = false;
    let initialized = false;
    const withStderr = (text) => {
      const tail = stderrTail.trim().split('\n').pop();
      return tail ? `${text}; codex said: ${tail.slice(0, 200)}` : text;
    };
    const stop = () => {
      child.stdin.destroy();
      child.stdout.destroy();
      child.stderr.destroy();
      if (child.exitCode === null && child.signalCode === null) {
        child.kill('SIGTERM');
        // Kept referenced so this script waits at most KILL_GRACE_MS and never leaves the child running.
        const killTimer = setTimeout(() => child.kill('SIGKILL'), KILL_GRACE_MS);
        child.once('exit', () => clearTimeout(killTimer));
      }
    };
    const finish = (result) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      stop();
      resolve(result);
    };
    const timer = setTimeout(() => finish({ error: withStderr('no reply within 20 s') }), TIMEOUT_MS);
    const send = (message) => child.stdin.write(`${JSON.stringify(message)}\n`);
    const handleLine = (line) => {
      let message;
      try {
        message = JSON.parse(line);
      } catch {
        return;
      }
      // Only responses to our own requests count; server requests and notifications carry `method`.
      if (!message || typeof message !== 'object' || 'method' in message) return;
      if (!('result' in message) && !('error' in message)) return;
      if (message.id === 1 && !initialized) {
        if (message.error) {
          finish({ error: withStderr(`initialize refused: ${message.error.message ?? 'unknown error'}`) });
          return;
        }
        initialized = true;
        send({ jsonrpc: '2.0', method: 'initialized' });
        send({ jsonrpc: '2.0', id: 2, method: 'account/rateLimits/read' });
      } else if (message.id === 2 && initialized) {
        const limits = message.result?.rateLimits;
        finish(limits && typeof limits === 'object'
          ? { limits }
          : { error: withStderr(message.error?.message ?? 'reply had no rate limits') });
      }
    };
    child.stdin.on('error', () => {});
    child.on('error', (error) => finish({ error: error.message }));
    // 'close' fires after stdout is drained, so a reply already written is still handled first.
    child.on('close', () => finish({ error: withStderr('codex app-server closed before replying') }));
    child.stderr.setEncoding('utf8');
    child.stderr.on('data', (chunk) => { stderrTail = (stderrTail + chunk).slice(-STDERR_TAIL); });
    child.stdout.setEncoding('utf8');
    child.stdout.on('data', (chunk) => {
      buffer += chunk;
      let end;
      while (!settled && (end = buffer.indexOf('\n')) >= 0) {
        const line = buffer.slice(0, end);
        buffer = buffer.slice(end + 1);
        handleLine(line);
      }
    });
    child.stdout.on('end', () => {
      if (!settled && buffer.trim()) handleLine(buffer);
      buffer = '';
    });
    send({ jsonrpc: '2.0', id: 1, method: 'initialize', params: { clientInfo: { name: 'agent-limits', version: '1' } } });
  });
}

function windowName(minutes) {
  if (minutes === 10080) return 'weekly';
  if (minutes === 300) return '5-hour';
  return Number.isFinite(minutes) && minutes > 0 ? `${minutes}-minute` : 'unnamed';
}

function utc(seconds) {
  const date = new Date(seconds * 1000);
  return Number.isNaN(date.getTime()) ? 'an unknown time' : date.toISOString().replace('T', ' ').slice(0, 16) + ' UTC';
}

// Returns null when the window cannot be judged: missing or impossible numbers, or a reset that is unknown or past.
function describeWindow(window, nowSeconds) {
  const { usedPercent, resetsAt, windowDurationMins } = window;
  if (!Number.isFinite(usedPercent) || usedPercent < 0) return null;
  if (!Number.isFinite(windowDurationMins) || windowDurationMins <= 0) return null;
  if (!Number.isFinite(resetsAt) || resetsAt <= nowSeconds || utc(resetsAt) === 'an unknown time') return null;
  const left = Math.max(0, 100 - usedPercent);
  const secondsToReset = resetsAt - nowSeconds;
  const windowLeftPercent = Math.min(100, (secondsToReset / (windowDurationMins * 60)) * 100);
  // Rounded to the two decimals it is printed with, so the printed pace and its advice always agree.
  const pace = Math.round((left / windowLeftPercent) * 100) / 100;
  const hours = secondsToReset / 3600;
  // Rounded down, so "23.9 h" never prints as "24.0 h" next to "less than 24 h away".
  const until = hours >= 48 ? `${(Math.floor(hours / 2.4) / 10).toFixed(1)} days` : `${(Math.floor(hours * 10) / 10).toFixed(1)} h`;
  return { left, hours, pace, line: `${usedPercent}% used, ${left}% left, resets ${utc(resetsAt)} (in ${until}), pace ${pace.toFixed(2)}` };
}

// Half-open bands, the same as AGENTS.md: [1.5, ∞) go hard, [1, 1.5) normal, [0.5, 1) smaller, [0, 0.5) essential only.
function paceAdvice(pace) {
  if (pace >= 1.5) return 'go hard';
  if (pace >= 1) return 'work normally';
  if (pace >= 0.5) return 'smaller batches';
  return 'only essential work, and tell the owner';
}

const UNKNOWN_RULES = [
  'Astra second review: no (reading unknown): Neon reviews alone; say why in the report.',
  'Astra worker fast mode: no (reading unknown): use serviceTier default.',
];

const gpt = await readGptLimits();
const nowSeconds = Math.floor(Date.now() / 1000);
console.log(`Reading at ${utc(nowSeconds)} (counts as unknown after 1 hour)`);
if (gpt.error) {
  console.log(`GPT: unknown (${gpt.error}). Do not assume there is plenty; say so when planning a batch.`);
  for (const line of UNKNOWN_RULES) console.log(line);
} else {
  const windows = [gpt.limits.primary, gpt.limits.secondary].filter((window) => window && typeof window === 'object');
  let weekly;
  let blockedNow = Boolean(gpt.limits.rateLimitReachedType);
  for (const window of windows) {
    if (Number.isFinite(window.usedPercent) && window.usedPercent >= 100) blockedNow = true;
    const name = windowName(window.windowDurationMins);
    const info = describeWindow(window, nowSeconds);
    if (!info) {
      console.log(`GPT ${name}: unknown (missing or impossible numbers, or the reset is unknown or already past)`);
      continue;
    }
    console.log(`GPT ${name}: ${info.line} -> ${paceAdvice(info.pace)}`);
    if (window.windowDurationMins === 10080) weekly = info;
  }
  if (blockedNow) {
    console.log(`GPT limit reached now${gpt.limits.rateLimitReachedType ? ` (${gpt.limits.rateLimitReachedType})` : ''}: new GPT tasks will fail until the reset.`);
    console.log('Astra second review: no (GPT limit reached now): Neon reviews alone; say why in the report.');
    console.log('Astra worker fast mode: no (GPT limit reached now).');
  } else if (weekly) {
    const astraReview = weekly.left > 30
      ? 'yes (more than 30% left)'
      : weekly.hours < 24 ? 'yes (30% or less left, but the reset is less than 24 h away)' : 'no (30% or less left and the reset is 24 h or more away): Neon reviews alone';
    console.log(`Astra second review: ${astraReview}`);
    console.log(`Astra worker fast mode: ${weekly.left > 60 ? 'allowed, not required (more than 60% left)' : 'no (60% or less left): use serviceTier default'}`);
  } else {
    console.log('GPT weekly window unknown.');
    for (const line of UNKNOWN_RULES) console.log(line);
  }
}
console.log('Claude: no read-only reading on this host; treat as unknown.');

const memInfo = readFileSync('/proc/meminfo', 'utf8');
const availableMb = Math.round(Number(/MemAvailable:\s+(\d+)/.exec(memInfo)?.[1] ?? 0) / 1024);
const [load1] = loadavg();
// The SaaS always keeps 3 GB available (AGENTS.md, Host resource safety): a job fits when it uses no more than the room.
const roomGb = Math.max(0, (availableMb - 3072) / 1024).toFixed(1);
const host = load1 > 16 || availableMb < 3072
  ? 'overloaded: stop your own heavy jobs and report (Host resource safety rule 5)'
  : load1 > 8 ? 'busy: wait before heavy jobs or new batches' : `ok, room for a heavy job of up to ${roomGb} GB`;
console.log(`Host: load ${load1.toFixed(2)}, ${availableMb} MB available -> ${host}`);
