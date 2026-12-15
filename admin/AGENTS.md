# admin Agent Guide

**This document supplements the root `saas/AGENTS.md`.** Read the root file first for monorepo rules.

## Project Purpose

`admin/` is the **internal-only** administrative panel for moderation, support, and operations tooling. It is not exposed to end users.

## Key Entry Points

- `src/app/app.routes.ts` – Route definitions
- `src/app/app.config.ts` – Angular bootstrap configuration
- `src/app/guards/admin-auth.guard.ts` – Authentication guard

## Architecture Notes

- Angular v21 standalone components + signals.
- Uses the same `plan_tier` and authentication patterns as `dimasite/`.
- All API calls go through the shared backend (`dimabot`).
- Keep sensitive operations behind proper admin role checks.

## Console navigation and shared pieces

The owner console has five main tabs:

- **Overview** (`/dashboard`): cross-channel activity, attention items, and AI spend.
- **Activity** (`/activity`): the merged activity feed and its filters.
- **AI** (`/ai`): AI usage, chat protection decisions, the Dima assistant, and Docs AI. The review queue (`/moderation-review`) and assistant refusals (`/assistant-refusals`) are reached from this area.
- **Users** (`/users`): user search and access to a channel workspace.
- **System** (`/observability`): system analytics, with its separate access guard.

Overview (`/dashboard`), Growth (`/growth`), Commercial (`/commercial`) and Insights (`/insights`) share report tabs inside the existing five main navigation destinations. Growth covers acquisition, adoption, activity and retention; Commercial covers observed gross payments, plans, credits, costs and overlapping segments. Data is partial first-party collection, not a billing ledger; unknown costs and amounts are not zero, and MRR and lifetime value are observed. Feature credit value is nominal, not cash revenue. Active free requires a known free plan. See `../dima-growth/README.md` for definitions and `src/app/services/growth-api.service.ts` for contracts.

The owner-only Engagement views are read-only: aggregate and private creator reports use the existing admin API. A creator report covers all linked accounts after server-side broadcaster resolution. Active creators include successful module use (including offline) or enabled live observations; a visit is not activity. Stream coverage reflects observed configuration or use, not socket uptime. The Step 4.6 producer targets Twitch; there is no live Kick producer in this repository. Collection has no backfill. See `../dima-growth/README.md` for stream states, denominators and limitations. Use `ops/checks/admin-engagement-browser.mjs` for this view.

The `/creators` and `/replays` pages are owner-only. Creator names and accounts come from the API's safe server-side join; never expose growth refs. A creator counts as active after a successful module use or a live observation with the bot enabled. Dashboard sessions alone never qualify. Replays are separately opted in, sanitized schematic interactions retained for seven days; treat repeat clicks and errors as possible friction. The player supports playback, seeking, speed, stepping and idle skipping. Use `ops/checks/admin-creators-browser.mjs` and `ops/checks/admin-replays-browser.mjs` against the candidate; see `../dimabot/ADMIN_CONSOLE.md` for the private API boundary.

The owner-only Insights tab presents cohort stages, retention, activity, journeys, feature use, coverage and collection health. Its selected period affects Insights only. Experiments and health are separate read-only reports. Show mature eligible denominators and unknown coverage honestly. Repeat use is on a later UTC date and can be less than 24 hours later. No UI experiment is enabled. See `../dima-growth/README.md` for definitions and limits.

Creator Health (`/creator-health`) and the independently reachable creator timeline (`/creator-timeline/:platform/:channelID`) are owner-only, read-only views. Compare observed current and prior periods only when covered; distinguish use, enabled quiet, disabled and unknown streams. Show sample sizes and incomplete 14-day prepayment or cancellation lookbacks. Silence or no observed streams does not establish abandonment or churn, and a cancellation event is historical evidence. Timeline replay links point only to separately opted-in recordings. Use `ops/checks/admin-creator-health-browser.mjs`; see `../dima-growth/README.md` for scope and limits.

The Gifts page (`/gifts`) is reached from the Overview attention row (`/gifts?status=needs_support`), AI hub (Gifted credits), or a channel workspace’s AI & credits tab (Gifts sent and received, `/gifts?channel=<id>`). Filters are in the URL, and `?gift=<id>` opens the detail sheet; Try again now asks for confirmation.

The account menu contains Settings, Test an email, and Read a server file. A channel workspace at `/channels/:channelID` uses one shared frame and eight tabs: Overview, Activity, Commands, Twitch events, Protection, AI & credits, Referrals, and Bot log. `ChannelWorkspaceService` shares the channel data with its tab pages. Commands can be created, edited, enabled, disabled and deleted, including built-ins; the editor exposes Runs/`func`, blocks and rule JSON, keyword match and command/keyword switching. New or changed command triggers allow letters and numbers only because chat stops at the first symbol. Twitch events exposes all stored settings, including unused duplicate rows, and edits Bits rules through the site's API. Owner command and event writes bypass streamer plan and built-in locks while retaining validation; edits take effect in chat immediately without notifying the streamer. Referrals shows the inviter, codes and invited people and allows the owner to set, move or remove an inviter. Manual referrals do not receive the first-subscription referral discount.

Reuse `src/app/shared/format.ts` for formatting, `src/app/shared/feed/` for feed rows, `src/app/shared/day-bars/` for daily bars, `src/app/shared/channel-picker/` for channel selection, and `src/app/shared/decisions/` for decision views. Feed row wording belongs only in `src/app/shared/feed/feed-format.ts`; do not duplicate it in pages. The API contract services are `src/app/services/feed-api.service.ts`, `src/app/services/overview-api.service.ts`, `src/app/services/decisions-api.service.ts`, `src/app/services/usage-api.service.ts`, `src/app/services/assistants-api.service.ts`, `src/app/services/channel-debug-api.service.ts`, `src/app/services/channel-api.service.ts`, `src/app/services/gifts-api.service.ts`, and `src/app/services/referrals-api.service.ts`; reuse `src/app/services/api-util.ts` for shared API utilities. The backend mirrors these interfaces. See `../dimabot/ADMIN_CONSOLE.md` for the backend and data rules.

## Design system & UX

- **Read the `live-first` skill before any admin UI work** (`.claude/skills/live-first/SKILL.md`, section "Admin site"). The admin uses the same Live First language as dimasite: light/dark + accent via `ThemeService`, tokens and shared `.lf-*` primitives in `src/styles.css`, page layout in component CSS.
- UX first: every page leads with a plain-language answer to the operator's question and puts the next action beside it. Anything with a real side effect (emails, credit grants, EventSub tests) is confirmed with exactly what will happen.
- Mobile is a first-class citizen equal to desktop: bottom tab bar, bottom-sheet dialogs, 44px targets; check 320/390 and 1280px in both themes (`ops/checks/admin-ui.mjs`).

## Styling

Follow the hybrid styling policy defined in `dimasite/AGENTS.md`: shared admin primitives in `src/styles.css`, page-level layouts in component-scoped `.css` files. The production `anyComponentStyle` budget in `angular.json` warns at 8 kB and errors at 16 kB per component stylesheet.

## Responsive Design Priority

- **Mobile-first approach**: Design and implement for the smallest viewport first (320px–480px base).
- Progressively enhance for tablet (768px+) and desktop (1024px+) breakpoints.
- Prefer `min-width` media queries over `max-width` (mobile-first).
- Always test layouts on real mobile devices or mobile emulation before considering desktop complete.

## Access Control

- Administrative routes are protected by `admin-auth.guard` and the Twitch user ID whitelist in `src/app/config/admin-whitelist.ts`.
- `/observability` uses the separate `analytics-auth.guard`. It requires a valid session and asks the analytics API to authorize the user through its owner or explicit grant; it is not restricted by the admin whitelist.
- Keep route guards aligned with the server-side checks. A client route guard is not a substitute for backend authorization.

## Production Verification & Deployment

- Use `scripts/saas-ops` target `admin` and [`../ops/README.md`](../ops/README.md). `scripts/dima-update` is the human operator's tool; agents must not invoke or modify it.
- Preview with `scripts/saas-ops preview admin --port 4202` from the repository root. Inspect API/environment targets before interacting; test moderation and other mutations with mocks or designated test data. Check mobile/desktop layouts and changed flows, then Ctrl-C to stop the isolated preview.
- For an admin change, run `ops/checks/admin-ui.mjs`, `ops/checks/admin-growth-browser.mjs` for growth reports, `ops/checks/admin-insights-browser.mjs` for Insights, and the relevant page-specific `ops/checks/admin-console-*-browser.mjs` against the isolated preview or candidate. The general check covers new console pages at smoke level; the page checks exercise their behavior. Mock mutations and external requests.
- Run `scripts/saas-ops build admin`, then `verify admin-<run-id> --check <behavior-script>`, `deploy admin-<run-id>`, and `cleanup admin-<run-id>` through the same helper. Use the exact generated run ID. Builds occur outside the live directory; publication backs up and updates `admin/dist/admin/browser/` without restarting nginx.
- The helper verifies served entrypoints and restores the prior bundle on failure. Add relevant production smoke checks; use `rollback admin-<run-id>` for a regression discovered afterward.
- `admin/docker-compose.yaml` owns `dima-admin`. Nginx config changes require isolated validation, then a production `nginx -t` and targeted reload.

---

**This file is intentionally lightweight.** Add internal tooling patterns or moderation workflow notes here as needed. Root rules always take precedence.
