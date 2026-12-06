#!/bin/sh
# Installs the browser tools that ops/checks use (Playwright + axe) at a permanent
# path outside the repository and outside RAM-backed /tmp.
#
#   sh ops/browser-tools/install.sh            install or repair
#   SAAS_BROWSER_TOOLS=/other/path sh ...      another location
#
# Versions are pinned in package.json + package-lock.json beside this script.
# To upgrade: change the versions there, run `npm install --package-lock-only`
# in this folder, then run this script. It also downloads the Chromium build the
# pinned Playwright expects (into ~/.cache/ms-playwright) when it is missing.
# playwright-core is pinned too: without it npm adds the newest one beside it
# to satisfy @axe-core/playwright's peer dependency.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
dest=${SAAS_BROWSER_TOOLS:-/opt/saas-browser-tools}

mkdir -p "$dest" 2>/dev/null || true
if [ ! -d "$dest" ] || [ ! -w "$dest" ]; then
  sudo install -d -o "$(id -un)" -g "$(id -gn)" -m 755 "$dest"
fi
cp "$here/package.json" "$here/package-lock.json" "$dest/"
cd "$dest"
npm ci --omit=dev --no-audit --no-fund
# Downloads nothing when the matching browser build is already cached. The
# garbage collector stays off: on 2026-12-06 it deleted the Chromium build that
# the Playwright MCP server uses, because that install was not registered.
PLAYWRIGHT_SKIP_BROWSER_GC=1 npx --no-install playwright install chromium
SAAS_TOOLS_DIR="$dest" node -e '
const { chromium } = require("playwright");
(async () => {
  const browser = await chromium.launch({ args: ["--no-sandbox"] });
  const page = await browser.newPage();
  await page.setContent("<h1>ok</h1>");
  if (await page.textContent("h1") !== "ok") throw new Error("page did not render");
  console.log("Browser tools ready at " + process.env.SAAS_TOOLS_DIR + ": playwright " + require("playwright/package.json").version + ", chromium " + browser.version());
  await browser.close();
})().catch(error => { console.error(error); process.exit(1); });
'
