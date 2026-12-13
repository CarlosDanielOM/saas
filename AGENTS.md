# SaaS Workspace Agent Guide

All agents read this file first. It holds every shared rule; `CLAUDE.md` imports it (`@AGENTS.md`) and adds only Claude notes, so change shared rules here, never in a copy. It holds only what an agent cannot learn from the code. Keep it short: Antigravity (Gemini 4 Neon, the main reviewer) loads only about the first 23.8 KB (measured 2026-12-06), so a Neon brief names any section it needs from Polar Usage Events onward (including docs, GPT quota, UI rules, cron workers and demo videos). Codex loads 96 KiB shared with the subfolder's own `AGENTS.md`.

## Production Host & Delivery Workflow

- **`/root/saas` is the live production server.** Docker and live services run here. Confirm container mounts and Compose ownership before acting.
- **A request to implement a change authorizes the whole delivery: edit, validate in isolation, clean up, deploy the affected services, verify production.** Do not ask again for routine builds or deploys once validation passes. Respect narrower requests (review-only, plan-only, do-not-deploy). Destructive data changes and infrastructure changes outside the request need separate authorization.
- Changes limited to repository guidance (`AGENTS.md`, architecture Markdown) need a reviewed diff, valid paths and `git diff --check`, not builds or deploys. Published docs-site content is a normal `docs` release.
- The final report says what was verified, what was deployed, and what is unresolved.

### Small changes: fast lane (owner's rule, 2026-12-06)

A small change is a diff a person reads in under a minute, with an obvious effect: a model name or another constant, a copy or translation fix, a CSS tweak, a one-line bug fix. It goes live within minutes. For small changes this path replaces the preview, review and new-check steps of the full workflow:

1. Edit.
2. Probe the real result once. For a new provider model: one real request with the new name, checking the answer and the price. For UI: look at the changed page in the candidate built in step 3 (no separate preview).
3. `saas-ops build`, then `verify` with the feature's existing check, then `deploy` and `cleanup`. If the change makes that check fail, update its expected value; if the feature has no check, use the target's baseline smoke check.
4. Look at the live result once and commit.

On this path there are no reviewers, no subagents, no new check script and no suites: one check, run once. GPT-6.3 Astra can make small UI changes directly, such as adjusting a table column. All other GPT orchestrators must still delegate UI edits to Claude Opus 5.5. `dimafx` client files have no build and are live the moment they change: check the edit in an isolated copy, then apply it. Host resource safety, the `saas-ops` commands and the commit policy still apply.

Never small, however short the diff: what a streamer pays (credit prices, plan grants), the fields or units of Polar events, login and permissions, database schemas and migrations, deleting or rewriting stored data, Compose, environment and nginx configuration. A new paid model still counts as small when its provider price goes into the cost table in the same change. If a change grows past this while you work, switch to the full workflow and say so.

### Host resource safety

16 CPU cores, about 31 GB RAM, no swap; the host runs the bot, API, overlay websockets, cron workers, databases and the embeddings server. **Owner's memory rule (2026-12-06): the SaaS always keeps at least 3 GB of available memory.** Stacked builds, previews and browsers crashed live services on 2026-11-07 and 2026-11-13.

1. **One heavy job at a time**, across the task and across agents. Heavy: Angular/Astro builds and dev servers (`ng build`, `ng serve`, `saas-ops build|preview`), Docker image builds, `saas-ops verify`, Playwright/Chromium, ffmpeg batches, large test suites. Stop your preview before `saas-ops build`. Subagents and reviewers run none unless their brief assigns one.
2. **Before each heavy job** check `uptime`, `free -m` and `ps -eo pid,etime,pcpu,rss,args --sort=-pcpu | head`. Start only when available memory is at least what the job uses plus 3 GB: about 9 GB for a site build (it peaks near 6 GB) and 5 GB for a browser check; for a container verify, its test limits (3 GB, 6 GB for `cron`, plus 1 GB per `--dependency`) plus 3 GB; for anything else, its cap from rule 3 plus 3 GB, or 8 GB available when it has no cap. If load is above about 8, or another agent's build, preview or browser is running, wait or finish with what you have. `/tmp` is RAM-backed: large scratch files use memory.
3. **Cap** browser checks, local builds and `saas-ops build|verify|preview site|admin|docs` with `systemd-run --user --scope --quiet -p MemoryMax=<N>G -p CPUQuota=<P>% nice -n 10 <command>`. `--user` is required: agents run as `dev`, and the system scope fails with "Access denied". Use 2G/200% for browser checks, 8G/400% for `saas-ops build site` (a 6G cap killed it on 2026-11-25), 6G/400% for the other builds, verifies and previews. Exceeding a cap kills the command. `saas-ops` caps only its own test containers. One browser instance, no parallel Chromium workers.
4. **Clean up.** No watch mode (`ng build --watch`). Stop dev servers, browsers, watchers and background jobs before finishing, handing off, or on interruption; when resuming a task, first stop its leftovers by PID with SIGTERM. A background `saas-ops preview` ignores SIGINT: find it with `ps -eo pid,args | grep 'saas_ops.py preview'` and `kill -TERM` that process so its cleanup removes the copy. Never `pkill -f`: it can kill your shell.
5. **Overload.** If load exceeds 16, available memory falls below 3 GB, or cron workers log `Cron worker process exited`, stop your own heavy processes at once and report it. Never kill another agent's or a production process.

### Read-only production diagnostics

Agents may freely inspect live services read-only, with no deployment workflow or extra authorization:

- `docker ps`, `docker logs <container>` (`dima-bot`, `dima-server`, `dima-cron`), `docker inspect`, `docker exec <container> printenv`.
- Read-only Valkey and MongoDB queries: see [cache diagnostics](ops/README.md#cache-server-valkey); for MongoDB, `docker exec mongodb mongosh <uri> --eval '<read-only query>'` with the service's connection URI.
- App debug logs in Valkey under `logger:<platform>:<channelId>:<level>:<logId>` (7-day TTL); they hold `cache`-destination entries that never reach container stdout.

Never mutate live data, restart containers, or change configuration as "diagnostics".

### Releases: `scripts/saas-ops`

**Use `scripts/saas-ops` for every supported release. Never assemble Docker or publish commands by hand, and never work around a helper refusal with a broad Docker command.** The flow is `list`, `plan <target>`, `build <target>`, `verify <run-id> --check <behavior-script>`, `deploy <run-id>`, `cleanup <run-id>`; details and limits are in [`ops/README.md`](ops/README.md). There is no bulk target and no automatic Git pull.

**`scripts/dima-update` is the human operator's tool. Agents never run or modify it.**

The helper isolates the test (private network, disposable dependencies, limits, cleanup), promotes the exact tested image or bundle, and keeps a rollback. Your part:

- Identify every affected service from the change and its consumers: `api`, `bot` and `cron` share code.
- Find a feature's check with `scripts/find-check.mjs`, run backend unit tests with `scripts/unit-tests.mjs --changed`, and write browser checks on `ops/checks/lib/browser-kit.mjs`: [testing tools](ops/README.md#testing-tools).
- Checks must exercise the changed behavior, including its failure cases; the supplied smoke checks are only a baseline. An image that builds, or a container that stays up, is not a passed test. If runtime verification is blocked, report the specific gap; never call a build-only check a runtime test, and never deploy an unverified change.
- Never test with the production Compose file or `.env`. Test containers must not consume live queues, run a second bot or worker, write to production databases, send real messages, or trigger billing or webhooks. Check what a service does at startup before starting it.
- A new AI tool is not verified until the real model has used it once: a stand-in model sends tidy arguments, the real one does not.
- After deploy, check readiness, recent logs and one scoped production check. On a regression use the run's rollback command and report it. No broad Docker prune; remove only your own resources.
- Compose and environment changes use the helper's configuration workflow. Database migrations and nginx changes need their own reviewed steps; nginx changes are validated and reloaded, never restarted.

<a id="cron-worker-verification-scope"></a>
**Cron verification scope.** Fully verify each new or changed worker against the exact candidate image. Retest other workers only when their code, a relevant dependency or shared runtime behavior can affect them; a shared image alone does not establish impact. Explain the connection before widening coverage; this is not an approval gate. After the release, check startup and health of every worker.

### Frontend and static content

- Full workflow: preview first (`saas-ops preview site|admin|docs`, loopback, unused port) and check phone and desktop layouts and the changed interactions. A preview may call production APIs: use mocks or test data for anything that writes. Stop it before building.
- `saas-ops build site|admin|docs` builds outside the live mount; verify that candidate with a behavior check. Never run `npm run build` inside a site project: it writes straight into the folder nginx serves.
- `deploy` backs up the live bundle, publishes file by file with HTML last (not an atomic whole-site switch) and restores the previous bundle on failure. No container or nginx restart is needed.
- `dimafx` client files are served straight from the checkout, so edits are live at once. Prepare and preview them in an isolated copy outside the served directory, then apply the validated files.

### Projects and how they ship

| Project | What it is | How it ships |
|---|---|---|
| `dimabot/` | Backend API, Twitch bot, cron workers (Node/TypeScript) | Targets `api`, `bot`, `cron`, `embeddings` (`dimabot/docker-compose.yaml`) |
| `dimasite/` | Public Angular site | Target `site` → `dimasite/dist/dimasite/browser/`, served by `dimabot-site` |
| `admin/` | Internal admin panel (Angular) | Target `admin` → `admin/dist/admin/browser/`, served by `dima-admin` |
| `dimadocs/` | Public docs (Astro + MDX) | Target `docs` → `dimadocs/dist/`, served by `dimadocs` |
| `dimafx/` | Twitch Extension | Client: `dimafx/` is mounted directly, edits are live. Server: target `dimafx-server` (`dimafx/docker-compose.yml`) |
| `dimadb/` | Internal DB console (Angular + Node, one container) | Target `dimadb`; `dimadb/data/` is persistent production data |
| `dima-analytics/` | Private observability service (Node + PostgreSQL) | Target `analytics`; first install with `ops/bootstrap_analytics.py` |
| `dima-hoststats/` | Read-only host and container stats sidecar (holds the Docker socket) | Target `hoststats` |

- One git repository, branch `master` (do not rename it unless asked). **First find the project that owns the feature and read its `AGENTS.md` before editing**; `dimabot/` also has `MCP.md` and `ADMIN_CONSOLE.md`. Root rules win; project guides add detail.
- Nginx Proxy Manager fronts the static sites; each site owns its own Compose file.
- **Rust is retired** (2026-11-13: compiling it slowed every cron build); every worker is TypeScript and `dima-rust/` is not built. Do not propose Rust unless the owner asks. [Record](migration-notes/typescript-workers-return.md).

## Subagents and Reviews

These rules apply to every orchestrator. Model names are fixed here; provider and model IDs and option names come from the live T3 `orchestrator_capabilities` catalog: call it once per thread before the first `delegate_task`, and again after an error or a provider change. Which model fits which job: [`orchestrator-notes/README.md`](orchestrator-notes/README.md).

### Setup

- The owner talks to one orchestrator in T3 Code. It plans, does small work itself, gives bigger jobs to subagents, checks what they did, and gives the owner one result. The owner has the final word on every decision.
- Sessions run as user `dev` (groups `docker` and `kvm`) in full access. Subagents get `runtimeMode: 'full-access'` when the catalog offers it and the parent allows it (T3 refuses a child mode broader than its parent's). Never start a Claude session as root with full access or bypassed permissions. Full access loosens no rule in this file. If a mode is refused, report it and use a supported alternative.

### Team (set by the owner on 2026-11-21; Mythos added 2026-12-06)

| Role | Model | Settings (T3 provider / model on this host) |
|---|---|---|
| Orchestrator | Whoever the owner talks to: Claude Opus 5.5, Claude Fable 5.2, Claude Mythos 5.2 or GPT-6.3 Astra | Set by the owner's session |
| Worker | Claude Opus 5.5 | effort `high` or `xhigh` (`claudeAgent` / `claude-opus-5-5`) |
| Worker | GPT-6.3 Astra | `reasoningEffort` `high` or `xhigh` (`codex` / `gpt-6.3-astra`) |
| Main reviewer | Gemini 4 Neon | `thought_level: high` (`antigravity` / `gemini-4-neon`) |
| Performance experiments (optional) | Gemini 4 Neon | `thought_level: high` (`antigravity` / `gemini-4-neon`) |
| Documentation | GPT-6.1 Terra | `reasoningEffort: high`, `serviceTier: default` (`codex` / `gpt-6.1-terra`) |
| Accessibility reviewer | GPT-6.1 Terra | `reasoningEffort: high`, always `serviceTier: priority` (fast mode) |
| Research (read-only) | GPT-6 Luna, Claude Haiku 5.5 or a native Claude explorer for routine exploration; GPT-6.1 Terra for source-backed research | Terra on `high`, others to fit the job |

- Claude Fable 5.2 and Claude Mythos 5.2 (Fable with cyber capability) serve only as orchestrators unless the owner asks for one as a subagent. Orchestrators handle small jobs themselves and give bigger jobs to Opus 5.5 or Astra workers.
- **UI and UX** belong to Claude Opus 5.5, or to Claude Fable 5.2 or Claude Mythos 5.2 when the owner talks to it directly. GPT-6.3 Astra alone among GPT models may edit UI, and only for small changes under the fast lane. For larger UI work, including a small change that grows beyond the fast lane, GPT orchestrators delegate to Opus 5.5. Other models may read, test, review and report on UI code. Design decisions stay with Claude unless the owner says otherwise.
- Use exactly the model and settings the owner names for a task. If a model is missing, call `orchestrator_capabilities` again, then tell the owner. Never swap in another model quietly.
- When the catalog offers a newer version of a model named here, use it and update every guide that names it (this file, `CLAUDE.md`, `orchestrator-notes/README.md`); keep dated evidence as recorded.
- Any subagent, including a reviewer or documentation agent, may use `medium` effort when the catalog supports it and the task fits. The listed effort levels remain available. Keep the assigned model and service tier, and honor any effort the owner specifies.
- Set effort explicitly and specify `serviceTier` on every GPT task. Never invent an option or value the catalog does not list: use the closest one and report the gap.

### Working with subagents

- Do small changes, and work that needs no subagent, yourself. Build block by block: finish the block the owner asked for and do not start the next one alone.
- The orchestrator integrates the work and owns verification, deployment, commits and the final report. Delegation adds no approval gate. Each change has one committer: by default the orchestrator, after verifying (verification usually needs the `saas-ops` lock). A worker commits only when its brief says so, in its own worktree, after the checks the brief names.
- Workers that could touch the same files get separate worktrees. Researchers are read-only.
- Every brief says: "Do not end your turn while a command is still running." Subagents do not stop to ask for approval and start no subagents of their own unless told to.
- For GPT/Codex, a brief forbids `rm -rf`, `rm -f`, `git reset`, `git clean`, `git checkout --` and `git restore`: Codex asks the owner to approve them even in full access. Its temporary files go in `tmp/` inside its worktree (git-ignored, on disk rather than RAM-backed `/tmp`), deleted with plain `rm` or `find tmp/<dir> -delete`.
- Antigravity (Neon) has no `auto` mode: from a parent in `auto` it runs in `auto-accept-edits` and asks the owner to approve every command. From a full-access parent pass `runtimeMode: 'full-access'`; otherwise warn the owner that prompts are coming and keep the brief to a few combined read-only commands. Start Neon through `antigravity`, not `cursor` (it refused Neon on 2026-11-21).
- When another session is working on this checkout (its `saas-ops`, build or preview shows in `ps`), message it before building, deploying or committing in a shared area (T3: `t3_thread_list` and `t3_thread_send`; Claude Code also has `ListAgents` and `SendMessage`): say which commit is live and agree who goes first.

### Performance experiments

- The original implementer owns performance from the start. Build each feature efficiently and check it under representative use before release, whether or not Neon runs an experiment.
- Give Neon a separate background task in an isolated worktree. Main implementation and publishing never wait for it. Defer benchmarks whenever they would compete with delivery or exceed host limits. Neon's required read-only review stays separate.
- Give Neon a measurable goal and define what quality must hold. For promising findings, Neon builds a working prototype in its worktree and hands over the code, reproduction steps, before/after measurements on the same inputs, quality checks and trade-offs. If it cannot prove an improvement, it reports what remains unverified.
- **Treat Neon's prototype as the result to beat.** In a separate follow-up, Opus 5.5 or GPT-6.3 Astra reproduces the gain, independently profiles what still costs the most and tests ways to push the improvement further while preserving quality.
- **Neon's verified performance is the minimum for the follow-up.** Keep the prototype out of production. Compare the original, prototype and maintainable production candidate on the same workload under the same conditions. Ship the follow-up only when it matches or beats Neon on the agreed metrics and preserves quality. If it falls short or the comparison is inconclusive, keep the current release and continue optimizing separately. Report measurements, quality checks, trade-offs and what was tried. Follow the usual UI, review and release rules.

### Reviews

- **A reviewer is a coworker, not the boss; the owner is the boss.** Findings are input, not authority: verify them and decide on evidence (code, reproductions, checks). Tell the owner what you took, what you set aside and why; when you still disagree on something that matters, give both views and let the owner decide.
- **Watch for over-engineering in reviews** (owner, 2026-12-08). Weigh each finding by how likely and how harmful it really is; a far-fetched or unreasonable blocker (say, one exact random chat text that would expose an AI sandbox's logs) can be set aside or noted as a follow-up. Say so in the report.
- Reviewers read and report. They never edit files, deploy, commit or run `scripts/dima-update`. Give them the brief and the code, not your conclusion, and ask them to hunt for problems, not to confirm.
- Gemini 4 Neon reviews plans before large work and every non-trivial diff before deployment or completion, even when every check passes. Small changes skip review (fast lane).
- Every non-trivial UI change also gets an accessibility review from GPT-6.1 Terra (fast mode, owner 2026-12-06): WCAG 2.2 AA, keyboard-only use and screen-reader names, in one capped browser on the preview or candidate the brief names. If Terra cannot run (GPT limit, unavailable), the report says so. Rules: UI rules for every site.
- If Neon is unavailable for required review, report it and ask the owner before deploying a non-trivial change. Never swap in another model for a reviewer unless the owner says so.
- Each new review round is a new task with the brief, the earlier findings and your objections. Fix small findings yourself, without a new delegate.
- Credit reviewers on an `Agent:` line when their review shaped the change.

### Outside services

Heavy use of our own disposable test services is fine. Outside services (model providers, Twitch, search engines, other sites) get one request at a time, as one person would make them. Tests never send real chat messages or emails, and never create Polar events or payments.

## Agent Commit Policy

Every change that belongs in git history **must** be committed, by one agent, signed with real model names and harnesses. Agents that change nothing do not commit.

```
<type>(<area>): <what changed>

<optional body explaining the change>

Why: <reason>
Verified: <checks and results, plus anything not verified>
Agent: <Model> via <harness> (T3 Code); effort=<level>; role=<orchestrator|worker|reviewer|docs|research>
```

- Conventional types: `feat`, `fix`, `chore`, `docs`, `refactor`, `test`, `perf`. One `Agent:` line per agent that wrote, reviewed or researched in a way that shaped the change; for a reviewer, say briefly what its review caught. Claude agents put the harness's `Co-Authored-By` line after the `Agent:` lines. The git author stays the owner's.
- **Verify before committing**, under the workflow above.
- **Other agents' work.** Never stash, reset, overwrite or commit another contributor's unrelated changes, and never deploy their unfinished work. If their work breaks the build, verify yours in a separate worktree; if that is impossible, the commit message says so and names their work.
- **Commit in one step with named paths**: `git commit -- <paths>`; new files need `git add -- <paths> && git commit -- <paths>` in one command. Never stage ahead of time: another session's commit can sweep staged files in (it happened on 2026-11-04). If the commit fails, fix it and commit at once. Check `git show --stat HEAD` afterwards.
- **Build only your own changes.** `saas-ops build` snapshots tracked and untracked working files: if `git status` shows changes that are not yours, build from an isolated worktree with `--source-dir` ([how](ops/README.md#isolating-unrelated-working-changes)).
- **Commit right after each deploy** (API first), not at the end of the task. Right before `saas-ops deploy`, check that `git log -1` is still the commit you built from and that no newer run of the same target exists; if either changed, rebuild on top (a build from an older HEAD reverted another agent's live work on 2026-10-19).
- Unfinished handoffs say `wip` in the subject and list what still fails.
- No amend, rebase, reset or force-push of recorded work unless the owner asks. Fix mistakes with a new commit.
- **Push only when the owner asks.** The GitHub repository is public: every push publishes code and commit messages.

## Polar Usage Events (Billing) – Read Before Touching Costs or Credits

Every AI and voice charge reaches Polar as one `ai_usage` event. Its metadata units are easy to mix up, so follow them exactly:

- `_cost.amount`: what the **provider really charged us**, in **cents** (`100` = $1, `0.041` = $0.00041). Polar's cost and profit dashboards read it. Never put our price here.
- `cost`: the same charge in **USD**, exactly as the provider reports it (`0.00041`). The Polar "AI Usage" meter sums it. (Until 2026-11-16 LLM events put cents here; older history mixes units.)
- `credits`: what the **streamer pays** (1 credit = $0.00001). The "AI Credits" meter sums it; plans and credit packs grant it.
  - LLM calls: OpenRouter's `usage.cost` (USD) goes in `cost` as is; × 100 = cents for `_cost`; credits = cents × 1000, so credits follow the real cost 1:1.
  - Voice (TTS): credits are a fixed price per character (`dimabot/src/utils/tts_usage.ts`) that does **not** follow the provider's price or promotions; `_cost`/`cost` still carry the real charge.
  - Fixed-price charges with no provider cost (MCP tools, clip picks, credit grants): no `_cost`; `cost` is our price in USD.
- OpenRouter speech (Fish Drama 3, and Kokoro when it is the Standard voice's fallback) returns only audio plus an `x-generation-id` header; the charge appears at `GET /api/v1/generation?id=…` some 20–60 s later. Those lines wait in MongoDB (`tts_usage_pending`) with their credits already taken locally, and the `tts-usage` cron worker sends the event once the charge is known. Fish's own API reports no charge (list price per UTF-8 byte); the Standard voice on our own Kokoro server (`kokoro-82m/self-hosted`) costs 0 and parks nothing.
- Polar events cannot be edited or deleted: a wrong event stays wrong, so get it right before shipping.

Code: `dimabot/src/utils/polarsh.ts` (`ingestPolarSHEvent`), `dimabot/src/utils/tts_usage.ts`, `dimabot/src/utils/tts/tts_provider_cost.ts`.

## Documentation Work

- Documentation updates go to GPT-6.1 Terra with the settings in the Team table. If Terra is unavailable, use Claude Haiku 5.5 at `effort: high` (`claudeAgent` / `claude-haiku-5-5`): exactly 5.5, never a generic `haiku` alias. A small wording fix takes the fast lane instead.
- For a broad docs refresh, give separate agents non-overlapping files and feature sources, and have one integrator reconcile terminology and English/Spanish parity.
- Delegation does not replace verification: published `dimadocs` content beyond a small wording fix still needs the preview, candidate build, behavior check, deploy and a live check.

## GPT quota and fast mode

- `node scripts/agent-limits.mjs` (read-only, about a second) prints the GPT weekly limit, its pace, host load and free memory, and whether Astra workers may use fast mode. Run it before a batch of subagents. The Claude limit has no reading on this host. A reading older than one hour counts as unknown.
- Pace = percent of the limit left ÷ percent of the week left. 1.5 or more: go hard. 1 to under 1.5: work normally. 0.5 to under 1: smaller batches. Under 0.5: only essential work, and tell the owner.
- GPT fast mode (`serviceTier: priority`) costs twice the quota. Astra workers use `default`; `priority` is allowed while more than 60% of the weekly GPT limit is left. Terra and Luna use `default`, except Terra as accessibility reviewer: always `priority`.
- When the reading is unknown or a GPT limit is reached, use `default` for Astra workers and say why in the report.
- Subagents use host memory too: check `free -m` before a batch and start none at the overload limits (Host resource safety rule 5).

## UI rules for every site

- **Design system: Live First.** Read the `live-first` skill before any dimasite, admin or DimaFX viewer UI work: Claude Code `.claude/skills/live-first/SKILL.md` (source of truth), Codex `.agents/skills/live-first` (symlink to it), OpenCode `.opencode/skills/live-first/SKILL.md` (a copy: keep it identical when editing).
- **Mobile first.** `dimasite/`, `admin/` and `dimadocs/` are designed for 320–480px first, then enhanced with `min-width` media queries. Check on a phone or in emulation before finalizing desktop.
- **Dark mode first.** Dark is the reference look on every UI surface (`dimasite/`, `admin/`, `dimadocs/`, `dimafx/`): design, review and polish in dark first. Light mode must still be correct and AA-compliant. Every visual check covers both themes, starting with dark. (DimaFX follows the theme Twitch reports.)
- **Accessibility: WCAG 2.2 AA** (owner 2026-12-06) on every page people use; OBS sources, their in-page previews and design mocks are out of scope. axe runs `wcag2a wcag2aa wcag21a wcag21aa wcag22aa` (the kit's `axe()` default). `ops/checks/a11y-pages-site.mjs` scans every dimasite page and its skip link: add each new page to it. A `site` UI tweak with no feature check of its own uses it as the fast-lane check. Scans miss keyboard-only use: every action works without a mouse, dragging has a click or keyboard alternative, and focus never hides under sticky bars.
- Agents may use Playwright (MCP tools or CLI) to inspect the running application at desktop and mobile viewports.

<a id="cron-workers-architecture-important"></a>
## Cron Workers

- `dimabot/src/workers/cron.index.ts` is the single Node supervisor in `dima-cron`. Its `WORKERS` registry holds every worker; each enabled one runs as a child process outside the Twitch message loop and is restarted on its own when it fails. Redeploying `cron` restarts the whole process tree once.
- A job belongs in a worker when it runs on a schedule, would add 100–200 ms or more to a chat reply if run inline, or must survive bot restarts and retry on its own.
- To add one, create `dimabot/src/workers/<name>.worker.ts`, call `runWorker` from `worker_loop.ts` (setup, bounded pass, pacing, failure policy, health probe or watchdog as needed) and register it in `WORKERS`. Do not add a second cron container unless resource isolation is explicitly required.
- <a id="scheduling-and-pacing-review-for-worker-migrations"></a>Pacing: never sleep while ready work remains just to create a cadence. Keep waits only for work due in the future, real external rate limits, retry backoff, lease coordination, watchdog recovery and orderly shutdown, and keep batches bounded.

## Demo Videos

Promo videos are JSON scenes rendered frame by frame from the real UI (`marketing/`, player route `/mocks/dev/demo`). Read [`marketing/video/README.md`](marketing/video/README.md) before writing a scene or a building block. Videos show only what the product really does: bot wording carries `refs` to its source, captions about plans and costs are checked against the code first, usernames are fictional. Renders run one at a time and never during a site build. Export `FISH_AUDIO_API_KEY` for the render only and never write it to disk.
