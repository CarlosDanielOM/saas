# dimafx Agent Guide

**This document supplements the root `saas/AGENTS.md`.** Read the root file first for monorepo rules.

## Project Purpose

`dimafx/` is the Twitch Extension (client + server) that provides on-stream overlays, alerts, sound effects, and configuration UI for broadcasters.

## Key Entry Points

- `panel.html`, `config.html`, `mobile.html` – Extension UI entry points
- `panel.js` – Viewer storefront runtime shared by `panel.html` and `mobile.html` (same markup; `body.fx--mobile` widens the layout). `config.html` runs `config.js`.
- `server/server.go` – Extension backend in Go: routing, CORS, Local Test files (`main.go` starts it)
- `server/extension.go` – `/v1` endpoints; `auth.go` JWTs and Bits receipts; `twitch.go` Helix confirmation; `dimabot.go` API client; `review.go` and `diagnostic.go` serve the embedded `review/` and `diagnostic/` files

## Architecture Notes

- Client is lightweight HTML/JS (no heavy framework) for fast loading inside Twitch.
- Server is a small Go service (standard library only, since 2026-12-22; Node/Express before) that verifies Twitch Extension JWTs and proxies requests to the main `dimabot` API. The image holds one binary, no shell tools beyond Alpine's and no Node.
- Server rules that are easy to break: read untrusted JSON into maps, never tagged structs (Go matches struct fields case-insensitively); never tie an upstream call to the viewer's request context (closing the panel would cancel a purchase); send ambiguous mutations once, and only reads and Helix-confirmed purchases a second time; answer 5xx whenever the outcome is unknown, such as Twitch not confirming a receipt yet or an API answer that cannot be read (the panel drops a paid receipt on any other status below 500); never show or log Go's network error text with its URL.
- Assets (images, sounds) live in `assets/`.

## Twitch hosting rules (Hosted Test and release)

Twitch serves the uploaded zip from `<client-id>.ext-twitch.tv` under its own CSP (dev.twitch.tv/docs/extensions/life-cycle, "Asset Hosting"):

- **No inline scripts or inline event-handler attributes** (`onclick=`, `oninput=`…), in static HTML or in HTML that JS renders. Wire controls with `data-action` attributes and the delegated listeners at the end of `panel.js`; put page scripts in their own files (`config.js`). Google Fonts and inline `style=` are allowed.
- The Twitch helper (`https://extension-files.twitch.tv/helper/v1/twitch-ext.min.js`) is the **first** script in every HTML file (guideline 2.9).
- **API address**: every view calls the production extension backend `EBS_API` = `https://dimafx.domdimabot.com/v1` (dimafx-server's own routes, no `/api` prefix); only a loopback copy (local tests, checks) uses its same-origin `/api/v1` proxy. `https://dimafx.domdimabot.com` must be in the console's "Allowlist for URL Fetching Domains"; `https://api.domdimabot.com` (and the media storage origin it redirects to) in the image and media allowlists. The zip script refuses a bundle with any other API address.
- **Bits**: check `Twitch.ext.features.isBitsEnabled` (mandatory) and react to `features.onChanged`; take prices from `bits.getProducts()` when available and hide Bits checkout for SKUs that are missing or cost something else; send Twitch's `transactionID` **and** signed `transactionReceipt` to the server (the server only fulfills paid items with a verified receipt); ignore completions whose `initiator` isn't the current user. Product fields come as Twitch documents them (`cost.amount` and `inDevelopment` as strings; numbers and booleans also accepted). Paid completions are kept in `localStorage` (memory when storage is blocked) and retried until the server gives a final (4xx other than 401/408/425/429) answer; a 503 (e.g. Twitch's API briefly down) keeps the receipt. Each kept receipt belongs to its buyer (the receipt's `data.userId`): it is sent only while that account's shared ID, or the same Twitch session, is active, so it is never replayed under another account; receipts completed while logged out move to the account that logs in on the same page. A completion for this viewer that this panel didn't start (another open copy) is kept and, if no copy has sent it within a minute, sent without an item so the server turns it into credits. Outcomes are told as they are: credits back (`madeGood`), saved copy back (`restored`), refused or checker unavailable (`blocked` + `reason`), or a play on its way; an unclear credits/saved answer says they come back on their own instead of inviting another try. Test ("In Development") Bits products take no Bits, so the extension server rejects their receipts unless `DIMAFX_ALLOW_DEVELOPMENT_PRODUCTS=true`; set it only during Hosted Test and Twitch review.
- **Identity**: never call `requestIdShare()` on load, only from a viewer's tap. Opaque IDs starting with `A` are logged-out viewers: tell them to log in, keep Bits checkout available (Twitch prompts login), block free plays.
- **Copy**: Twitch guideline 6.5 bans describing Bits use as buy/purchase/spend (also avoid sell/price/cost/pay). Say "use", "play", "get". The client check fails on those words in EN and ES.
- **Audio** (guideline 2.4): preview sound starts off; the speaker button on the preview stage turns it on and the choice is remembered.
- **Viewer-typed TTS** (guidelines 6.2.8, 7.x): text is checked against the channel’s enabled blacklist, then by GPT-6 Luna Decisions before any Bits or credits are used, the sender's Twitch name is shown on stream with it, and the streamer can skip/remove plays from the DimaFX page.
- **Bits products**: one Twitch product per amount, SKU `bits<amount>` (bits5 … bits10000, 186 products; bands in `DIMAFX_BITS_TIER_BANDS`). An item's SKU is derived from its Bits amount, never chosen per item. Create or release them with `node ops/dimafx-bits-products.mjs` (dry run by default; `--apply`, `--release`).
- **Package for Twitch** with `python3 ops/dimafx-hosted-zip.py --source dimafx --out <file>.zip` (`--check` only checks); it refuses files that would break under the CSP (inline code, eval, outside scripts or stylesheets, unpackaged references, plain http, unknown origins, merge markers) and any API address other than `EBS_API`.

## Development

- Client files are served by nginx. For Twitch Local Test, the public extension server forwards GETs for the seven packaged assets to that nginx host. The server verifies live Bits transactions with Helix using its own extension OAuth client credentials. Only the private env file supplies the test-product switch, and test receipts grant no real credits.
- Server runs via Docker (`docker-compose.yml`). Test it with `go vet ./... && go test -race ./...` in `server/` (toolchain: `/root/saas/tmp/cron-go-lab/go/bin`); the image build runs the tests again.
- Configuration and panel UIs must respect Twitch Extension UX guidelines (small footprint, fast load).

## Production Verification & Deployment

- This checkout is on production. Follow the root workflow; successful isolated verification is followed by deployment as part of the requested implementation unless the user limits scope.
- **Client edits are immediately live:** `dimafx/docker-compose.yml` mounts the entire `dimafx/` directory into nginx. Prepare HTML/JS/CSS/assets changes in an isolated worktree/copy outside this directory. Serve that copy on an unused loopback port and check the affected panel/config/mobile flows with a mocked or controlled test extension context. Keep test fixtures and secrets outside the served directory.
- Preserve the previous client files, then apply only the validated changes to the production checkout. Verify the served result and restore those files if it fails. No client build or nginx restart is required. Stop/remove the preview resources.
- For server changes, use `scripts/saas-ops` target `dimafx-server`: plan, build, verify the generated run ID with [`ops/checks/dimafx-server.sh`](../ops/checks/dimafx-server.sh) (its header has the commands; the check itself is `server/check`, a Go program that drives the exact binary with a fake Twitch and API), then deploy and cleanup. See [`../ops/README.md`](../ops/README.md). Do not point test traffic at production or weaken production JWT verification.
- The helper promotes the exact verified image, checks readiness, and preserves rollback. Check relevant production behavior/logs and use `rollback <run-id>` for a regression. Direct client publication and nginx config changes remain separate workflows. `scripts/dima-update` belongs to the human operator; agents must not invoke or modify it.
- For nginx config changes, validate in an isolated container before applying; check with `nginx -t` and reload the affected production nginx process.

## Styling

- `storefront.css` holds the Live First tokens and styles for `panel.html`, `mobile.html` and `config.html`. Design for the 318×500 Twitch panel first, then the phone view.
- Theme follows Twitch (`Twitch.ext.onContext` → `html.dark`); copy is English/Mexican Spanish (es-MX) from Twitch's `?language=` via the `STRINGS` table in `panel.js`.
- Viewer UX rules: answer "can I play something on stream right now, and for how much?" first; Bits prices are gold pills, free is green; one tap never spends credits (tile asks to confirm); only claim what the backend guarantees (e.g. the receipt identifies the payer for credit recovery, sharing ID is needed to access the wallet).
- Behaviour check: `ops/checks/dimafx-client.mjs` (mocked Twitch + API under the Twitch CSP, browser-kit axe (WCAG 2.2 A/AA) and overflow at 318/320/390 in dark and light, and the OBS player with and without `media-sources.js`). Streamer queue controls on dimasite: `ops/checks/dimafx-queue-browser.mjs`.
- `nginx.conf` serves only the client files and `/api/`: the whole `dimafx/` checkout is mounted, so anything else must stay a 404.
- New CSS follows the `live-first` skill and the tokens already in `storefront.css`.

---

**This file is intentionally lightweight.** Add extension-specific patterns, JWT handling notes, or asset guidelines here as the extension evolves. Root rules always take precedence.
