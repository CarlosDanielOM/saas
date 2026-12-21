# Logo banner discount

**Live since 2026-12-21** (cron, api, bot, site, admin). Written as the plan; the parts below describe what runs. Not yet
seen in a real OBS browser source: the checks use a page that imitates OBS's events. Checks: `ops/checks/overlay-brand-banner-api.mjs`,
`overlay-brand-banner-browser.mjs`, `polar-cost-units.mjs` (a discounted charge from the key to the Polar event),
`logo-discount-usage-browser.mjs`, `admin-logo-discount-browser.mjs`.

A streamer who shows a DomDimaBot logo banner in an Overlay Studio scene that is live in OBS, while their Twitch
stream is live, pays 10% fewer AI credits for every charge whose work happens during that time. Owner decisions
(2026-12-21):

- **Eight banners** to choose from: 1 Neon Sign, 2 Holo Foil Card, 3 Signal Pill, 4 Lower Third, 5 Arcade CRT,
  6 Orbit Sticker, 8 Mascot on Duty, 10 Circuit Flow. Sources: `marketing/widgets/logo-banners/` (perf-optimized in
  b9e103778; do not add `requestAnimationFrame` loops or timers to them).
- **Minimum size, one rule**: the wordmark letters at least 22 px tall on a 1080p canvas (wordmark ≥ 12% of the
  canvas width). On 1920×1080: 1 405×113, 2 460×186, 3 375×102, 4 740×93, 5 410×141, 6 280×280 (no wordmark: same
  robot size as the others), 8 320×256, 10 405×124. The minimum scales with the scene width:
  `minW = ceil(sceneWidth × minW1080 / 1920)`.
- **Move and enlarge only.** Aspect ratio fixed, never below the minimum, no colour, opacity, border, shadow, crop,
  rotation or other style, cannot be hidden. Choosing which of the eight designs is allowed. Partly off canvas = not
  eligible.
- **As strict as possible inside our own Studio and renderer.** OBS-side covering (a webcam stacked above the browser
  source in OBS) is out of reach; the owner spot-checks streams.
- **Instant discount, always rounded up**: `discounted = ceil(credits × 9 / 10)` in integer maths (7 → 6.3 → 7;
  30 → 27). So charges of 1–9 credits save nothing; they carry no discount label. Charges of 0 or less (grants,
  free reviews, `NoCharge`) are untouched.
- **Only while the Twitch stream is live.**

## Shared contract (both sides code against this)

- Banner spec table (design id → name, design w×h, `minW1080`) lives in `src/overlays/widget-contract.ts` (or a new
  portable file added to `FILES` in `scripts/sync-overlay-widget-contract.mjs`) so saas-ops checks the copies.
- Valkey `twitch:<channelId>:brand-banner:verified` = JSON `{ since, sceneId, design }`, TTL 45 s, written only by
  the API verifier (part 4) and only while every check passes **including stream live**. Its presence is the whole
  eligibility test for billing (part 5). Never store `publicId` (it is the overlay link secret).

## Parts

### 1. Banner widget kind (`brand-banner`)

- New `WIDGET_DEFINITIONS` entry: placement `scene` only, config `{ design: '01'|'02'|'03'|'04'|'05'|'06'|'08'|'10' }`.
  `defaultSize` is one static value per kind; the per-design size comes from the spec table when the layer is
  created and whenever the design changes. Run `node scripts/sync-overlay-widget-contract.mjs`.
- The scene renderer today mounts `app-overlay-layer` (text/shape/image/video/animation only) for `static`
  delivery and `app-overlay-widget-host` only for `state`/`code`
  (`dimasite/.../overlay-scene-renderer.component.ts:24-31`). Mount the banner's renderer outside the
  `staticPlaybackKey` / `.art` wrapper so design replay and `staticShown()` never tear it down or hide it.
- Art: `marketing/widgets/logo-banners/build.mjs` also emits one generated, lazy-loaded TS module for the site (the
  shared `defs` once + the eight page bodies, like the gallery's `DM_DEFS`/`DM_PAGES`), checked for staleness. The
  banner draws in `<iframe sandbox="allow-scripts" [srcdoc]>`: immutable chunk caching, no new route, no nginx
  `$frame_policy` change, works when the overlay is nested.
- `OVERLAY_PROTOCOL` 2 → 3. Sources below 3 never count as verified (an old page cannot draw or report the banner);
  the Studio asks the streamer to refresh that OBS source. Add a `compat.ts` note if needed.

### 2. Validator (`src/overlays/store.ts`)

Server-side, because old editor tabs can still drag and resize anything:

- Pass the validated scene canvas into `widgets()` (today it has no scene size, `store.ts:36,209`).
- For `brand-banner` only: drop every style field (`opacity`, `color`, `shadow`, `border*`, `radius`, `font*`,
  `mediaUrl`, `name`...), force `visible: true`, fix the height from the width and the design's aspect ratio, clamp
  the width up to the scene's minimum; at most one per scene (reject a second); move it to the end of `widgets`.
- Same rules when the scene size or the design changes.

### 3. Studio editor (site, Live First, UI by Claude)

- Palette item "DomDimaBot banner" with a design picker (the eight, live thumbnails).
- Always the top layer: pinned to the end, new layers go under it; reorder, drag-reorder, duplicate,
  show-on-stream and style controls skip or hide it. Resize keeps the aspect ratio and stops at the minimum;
  exact W sets H; X/Y free. Re-clamp when the canvas size or design changes. Keyboard move and resize work.
- An offer card on the layer: "Show our logo, get 10% off AI credits" with the live status and the first failing
  reason in plain words, from `GET /overlay-studio/:channelID/brand-banner`.
- Studio = OBS parity: the same renderer and banner art in both.

### 4. OBS page report and API verification

**Page (protocol 3)**, sent with `overlay-health` (load, every change, every 15 s) as `banner-state`:
`obs` (`window.obsstudio` exists), `active`/`shown` (last `obsSourceActiveChanged` / `obsSourceVisibleChanged`,
unknown until the first event; `getStatus`/`getCurrentScene` only in a non-blocking try/catch, never waited on),
`visible` (`document.visibilityState`), `viewport` (`innerWidth × innerHeight`), the banner iframe's
`getBoundingClientRect()`, its iframe `load` result, the computed `display/visibility/opacity/filter/mask/clip-path`
of the iframe and its ancestors (compare `.canvas` transform to the expected `matrix(scale,0,0,scale,0,0)`, not
`none`), `revision`, `layerId`. No `elementFromPoint` grid (the scene renderer is `pointer-events:none`, and
custom CSS beats it in one rule) and no timer inside the banner pages.

**API (`src/overlays/live/`)**, every 15 s, only for channels with peers ∪ currently verified channels:

- some peer on protocol ≥ 3 whose **published** scene has a banner that is last, fully on canvas, ≥ minimum,
  correct aspect ratio; the scene is at least 1280×720 (blocks the tiny-canvas trick: a 320×180 scene in a 320×180
  source would pass every relative check);
- that peer's latest `banner-state` (≤ 45 s old, same revision and layer): `obs`, `active !== false`,
  `shown !== false`, `visible`, viewport aspect = scene aspect and width ≥ 98% of the scene width, drawn box inside
  the viewport and ≥ minimum × scale, iframe loaded, no hiding style;
- Twitch stream live: `getLiveChannelsByChannelIdMap()` (`site:analytics:live:channels`, `requireFresh: true`,
  one GET per tick for all channels; fails closed if Helix polling stops).
- After a publish, allow one tick of grace for the page to report the new revision, only if the new published scene
  still passes the server-side rules.
- Failing reasons are computed on demand for the Studio endpoint, ranking peers (requested scene, OBS over plain
  tabs, closest to passing).
- `brand_banner_sessions` (Mongo, minimal: `channelId, sceneId, design, startedAt, endedAt`, 400-day TTL) for the
  owner's spot checks; close open sessions on startup. Single `api-server` process (no Socket.IO adapter).

### 5. Discount in billing (TypeScript and Go, both live)

- One pure helper per language, shared test vectors: `ceil(credits × 9 / 10)` for `credits > 0`; a discount
  "applies" only when it saves ≥ 1 credit. Only then add metadata `discount: 'brand_banner'`, `discount_bps: 1000`,
  `credits_list`.
- `ingestPolarSHEvent` (`src/utils/polarsh.ts`, before `chargeCredits` ~481) and Go `billing.Usage.event()`
  (`cron-go-trio/internal/billing/usage.go`, before `NoCharge` ~204) take a discriminated input:
  `{ mode: 'apply', eligible }` or `{ mode: 'preapplied', listCredits }`. Polar event, local debit
  (`recordAiCreditUsage`) and receipt all read the final `metadata.credits`.
- Never change `_cost.amount`, LLM `cost` or TTS `cost` (real provider charge). On the fixed-price generic branch
  (`mcp_tool`, `vod_clip_recommendation`), `cost` is our price in USD, so it follows the discounted credits.
- Eligibility = one Valkey GET of the key above (fail closed), decided **when the work happens** and carried with
  the charge:
  - chat / `generateStandaloneText` / `AiMessage` / Go `commandai`: once at the start of the turn, threaded to every
    `trackUsage` round;
  - TTS: in `trackTtsUsage` after `dimafxFishCoverage`, then `preapplied` to `parkTtsUsage`, the fallback
    `sendTtsUsageEvent`, the `tts_usage_pending` row (Mongoose + Go `Pending` + TS `PendingTtsUsage`), Go
    `Pending.Event`, and the TS rollback worker `src/workers/tts_usage.worker.ts`;
  - moderation: store `brandBannerEligible` on `ModerationDecision.charge` at review time, keep `billableCostUSD`
    at list, pass it in `maintenance.go` / `semantic_worker.ts`;
  - clips: snapshot onto the queued job at `POST /clip-recommendations/:channelID/queue` (`false` for
    `stream_offline`), persist on `cliprecommendations` (Go + TS schema), check the balance against the
    effective credits, pass to billing with list price as input;
  - stream / weekly / monthly summaries: explicitly not eligible.
- Receipts: `discount` + `listCredits` through the whole TS + Go pipeline (`ai_usage_receipt.schema.ts`,
  `ai_usage_ledger.ts`, `ai_usage_queries.ts` projection, `ai_usage_receipts.ts` normalize, Go `billing/receipt.go`,
  `usage/receipt.go`, `usage/polar.go` backfill).
- Growth tallies (`llmCreditsForCost`, Go `LLMCreditsForCost`) and MCP holds stay at list price (holds higher is
  safe).
- Polar events cannot be edited: unit tests on the exact event shapes in TS and Go before release; checks never send
  real Polar events.

### 6. Usage pages and admin

- `savedCredits` aggregated in both dashboards (`ai_usage_dashboard.ts`, Go `usage/dashboard.go`), cached
  dashboards recomputed, exposed at the top level of `/billing/ai-usage/summary` so Free, Premium and Pro all see
  "credits saved this month". Pro and admin itemized rows show the list price struck through and "10% logo
  discount".
- Admin channel page: banner status now, the latest sessions, credits saved in the selected usage window.

## Release order and checks

`cron` → `api` → `bot` → `site` → `admin`. Open OBS sources keep the old bundle until refreshed: they are simply
never verified until then. Checks: discount maths + event shapes (TS + Go, every path above incl. TTS pending and
the fallback), validator rules, protocol 3 report, verifier decisions (each failing reason, tiny canvas, grace,
restart), Studio editor (place, pick design, resize clamps, pinned on top, status card, keyboard),
`overlay-api-suite.sh`, `overlay-widget-modules-*`, `overlay-renderer-parity-browser.mjs`, `demo-player.mjs`,
usage page; Neon diff review and a Terra accessibility review of the Studio and usage UI.

## Not covered

- Overlays narrower than 1280 px (a vertical 1080×1920 canvas): the banner can be placed but earns no discount.
- OBS-side covering, cropping, scaling or hiding of the browser source (the owner spot-checks streams).
- Faked page reports (anyone with the overlay link can connect).
- OBS 30 draws the banners at full frame rate (more CPU), same look.
