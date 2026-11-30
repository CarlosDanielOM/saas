// Site speed releases (2026-11-30): the speed check plus the existing checks for the pages
// those changes touch (lazy commands/error pages, login, dashboard guard, Spanish dashboard).
// saas-ops verify takes a single --check; checks run one at a time (one browser at a time).
// Checks are referenced by absolute path because verify runs this file from a copy.
import { spawn } from 'node:child_process';
import { mkdirSync } from 'node:fs';
const dir = process.env.SITE_SPEED_CHECKS_DIR || '/root/saas/ops/checks';
const checks = (process.env.SITE_SPEED_CHECKS || 'web.py,site-speed-startup,site-speed-b,public-commands-web,error-pages-browser,login-return-browser,pet-privacy-browser,dashboard-activity-site,dashboard-insights-site,dashboard-chart-labels').split(',');
const run = (name) => new Promise((resolve) => {
  const started = Date.now();
  const [cmd, file] = name.endsWith('.py') ? ['python3', `${dir}/${name}`] : [process.execPath, `${dir}/${name}.mjs`];
  // Each check gets its own screenshot folder on disk (old /tmp folders can be root-owned).
  const shots = `${process.env.SITE_SPEED_SHOTS || '/root/saas/tmp/site-speed-shots'}/${name.replace(/\.\w+$/, '')}`;
  mkdirSync(shots, { recursive: true });
  const child = spawn(cmd, [file], { env: { ...process.env, SAAS_SCREENSHOT_DIR: shots }, stdio: ['ignore', 'pipe', 'pipe'] });
  let out = '';
  child.stdout.on('data', (d) => { out += d; });
  child.stderr.on('data', (d) => { out += d; });
  child.on('close', (code) => resolve({ name, code, out, seconds: ((Date.now() - started) / 1000).toFixed(1) }));
});
let failed = false;
for (const name of checks) {
  const r = await run(name);
  console.log(`${r.code === 0 ? 'PASS' : 'FAIL'} ${r.name} (${r.seconds}s)`);
  if (r.code !== 0) { failed = true; console.log(r.out.slice(-4000)); } else console.log('  ' + r.out.trim().split('\n').at(-1));
}
if (failed) process.exit(1);
console.log('PASS site speed suite');
