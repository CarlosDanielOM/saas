# SaaS Workspace Agent Guide

**This is the root navigation document for the entire monorepo.** All agents must read this file first. It holds every shared rule; `CLAUDE.md` imports it (`@AGENTS.md`) and adds only Claude-specific notes, so change shared rules here, never in a copy. Sections are ordered by importance, because harnesses load only the start of this file: Antigravity (Gemini 4 Neon) about the first 24 KiB, and Codex the first `project_doc_max_bytes` of the AGENTS.md files on its path (96 KiB on this host, shared with the subfolder's own `AGENTS.md`). Keep the mandatory rules first and this file short: it holds only what an agent cannot learn from the code.

## Production Host & Delivery Workflow

**This checkout, `/root/saas`, is on the actual production server.** Docker and live services are available here. Do not assume this is a development-only machine or that Docker is unavailable. Confirm current container mounts and Compose ownership before acting; the paths below describe this host.

**A request to implement a change authorizes the complete delivery workflow: edit, validate in isolation, clean up temporary resources, deploy the affected services, and verify production.** Proceed without asking again for routine builds or targeted deployment after validation passes. Respect narrower requests such as review-only, plan-only, or do-not-deploy. Destructive data changes or infrastructure changes outside the requested scope require separate authorization.

### Small changes: fast lane (owner's rule, 2026-12-06)

A small change is a diff a person reads in under a minute, with an obvious effect: a model name or another constant, a copy or translation fix, a CSS tweak, a one-line bug fix. It goes live within minutes. For small changes this path replaces the preview, review and new-check steps of the full workflow below:

1. Edit.
2. Probe the real result once. For a new provider model: one real request with the new name, checking the answer and the price. For UI: the changed page in the built candidate (no separate preview).
3. `saas-ops build`, then `verify` with the feature's existing check, then `deploy`. If the change makes that check fail, update its expected value; if the feature has no check, use the target's baseline smoke check.
4. Look at the live result once and commit.

On this path there are no reviewers, no subagents, no new check script and no suites: one check, run once. Host resource safety, the `saas-ops` commands and the commit policy still apply.

Never small, however short the diff: what a streamer pays (credit prices, plan grants), the fields or units of Polar events, login and permissions, database schemas and migrations, deleting or rewriting stored data, Compose and environment configuration. A new paid model still counts as small when its provider price goes into the cost table in the same change. If a change grows past this while you work, switch to the full workflow and say so.

### Host resource safety (do not overload production)

This checkout is on the live production server: 16 CPU cores, about 31 GB RAM, and no swap. It runs the bot, API, overlay websockets, cron workers, databases, and embeddings server. **The one memory rule (owner, 2026-12-06): the SaaS always keeps at least 3 GB of available memory.** Stacked builds, previews and browsers crashed live services on 2026-11-07 and 2026-11-13.

1. Run only one heavy job at a time across the task. Heavy jobs include Angular/Astro builds and dev servers (`ng build`, `ng serve`, `saas-ops build`, `saas-ops preview`), Docker image builds, `saas-ops verify`, Playwright/Chromium, ffmpeg batches, and large test suites. Never start one while your own preview, watch build, or browser is running; stop the preview before `saas-ops build`.
2. Before each heavy job, check `uptime`, `free -m`, and `ps -eo pid,etime,pcpu,rss,args --sort=-pcpu | head`. Start the job only when available memory is at least what the job will use plus 3 GB: about 9 GB for a site build (it peaks near 6 GB), 5 GB for a browser check, 6 GB for a container verify (9 GB for `cron`); for other jobs count their cap from rule 3. If load average is above about 8, or another agent's build, preview, or browser is running, wait or finish with what you have; do not stack jobs. `/tmp` is RAM-backed tmpfs; large scratch files consume memory.
3. Cap browser checks, local builds, and `saas-ops build|verify|preview site|admin|docs` with `systemd-run --user --scope --quiet -p MemoryMax=<N>G -p CPUQuota=<P>% nice -n 10 <command>`. Agents run as user `dev`: the system scope (without `--user`) needs root and fails with "Access denied", while the user scope applies the same memory and CPU caps. Use 2G and 200% for browser checks, 8G and 400% for `saas-ops build site` (a 6G cap killed it on 2026-11-25; it finishes in about 80 seconds), and 6G and 400% for other local Angular builds and the remaining site/admin/docs build, verify, and preview commands. Children inherit the cap; exceeding it kills the capped command. `saas-ops` caps only test containers, not these host processes. Use one browser instance and no parallel Chromium workers.
4. Never use watch mode such as `ng build --watch`. Stop dev servers, browsers, watchers, and background jobs before finishing, handing off, or on interruption. When taking over or resuming a task, first find and stop that task's leftover preview, build, or browser by PID with SIGTERM. A background `saas-ops preview` ignores SIGINT: find it with `ss -ltnp | grep :<port>` or `ps -eo pid,args | grep 'saas_ops.py preview'`, then run `kill -TERM <pid>` on the `saas_ops.py preview` process so its normal cleanup removes the copy. Do not use `pkill -f`, which can kill your shell.
5. Delegated agents and reviewers are read-only unless their brief explicitly assigns a build or check. Only one agent in a task may run heavy jobs at a time.
6. If load exceeds 16, available memory falls below 3 GB, or cron workers log `Cron worker process exited`, immediately stop your own heavy processes and report the overload. Never kill another agent's or a production process.

### Read-only production diagnostics

Agents may freely use **read-only** inspection commands against live services when investigating issues — no deployment workflow or extra authorization is required. This includes:

- `docker ps`, `docker logs <container>` (e.g. `dima-bot`, `dima-server`, `dima-cron`), `docker inspect`, `docker exec <container> printenv`
- Read-only queries against Valkey and MongoDB; see [cache diagnostics](ops/README.md#cache-server-valkey). For MongoDB, use `docker exec mongodb mongosh <uri> --eval '<read-only query>'` with the service connection URI; never write, update, or delete.
- Application debug logs stored in Valkey under `logger:<platform>:<channelId>:<level>:<logId>` (7-day TTL), which capture `cache`-destination entries that never reach container stdout

Never mutate live data, restart containers, or alter configuration under the guise of diagnostics.

### Use the executable agent workflow

**For supported code/assets releases, agents must use `scripts/saas-ops` rather than assembling Docker or publication commands manually.** Read [`ops/README.md`](ops/README.md) for the exact workflow and limits. Start with `scripts/saas-ops list` and `scripts/saas-ops plan <target>`, then `build <target>`, `verify <run-id> --check <behavior-script>`, `deploy <run-id>`, and `cleanup <run-id>`. The generated run ID fixes the target throughout verification, deployment, rollback, and cleanup. No arguments prints help; there is no bulk target or automatic Git pull.

**`scripts/dima-update` is the human operator's manual tool. Agents must not invoke or modify it.** It is intentionally separate from the agent workflow.

The helper snapshots current project files, tests a candidate, promotes the exact tested image/bundle, checks ownership before cleanup, and preserves rollback artifacts. Checks must exercise the changed feature; the supplied smoke checks are only a baseline (small changes: see the fast lane above). Use `preview site|admin|docs` for isolated frontend development previews. Configuration/migration changes and the directly served `dimafx` client require their separately reviewed workflows; do not work around a helper refusal with a broad Docker command.

### Backend and container services

`saas-ops build` and `verify` do the isolation themselves: a uniquely tagged candidate, generated container names, a private network, disposable dependencies, CPU and memory limits, and cleanup. Your part:

- Identify every affected service from the change and its consumers: `api`, `bot` and `cron` share code.
- Never test with the production Compose file or `.env`. Test containers must not consume live queues, run a second bot or worker, write to production databases, send real messages, or trigger billing or webhooks. Check what a service does at startup before starting it.
- Exercise the changed behavior, including its failure cases. An image that builds, or a container that stays up, is not a passed test. If runtime verification is blocked, report the specific gap; never call a build-only check a runtime test, and never deploy an unverified change.
- A new AI tool is not verified until the real model has used it once: a stand-in model sends tidy arguments, the real one does not.
- After deploy, check readiness, recent logs and one scoped production check. If the release introduces a regression, use the run's rollback command and report it. Never use broad Docker prune commands or remove resources that are not yours.

### Cron worker verification scope

Fully verify each new or changed worker against the exact candidate image. Retest existing workers only when their code, a relevant dependency, or shared runtime behavior can affect them; a shared image alone does not establish impact. Scope regression checks to the identified impact and explain the connection before expanding coverage; this is not an approval gate. After replacement, check startup and health for every existing worker. Preserve isolated behavior checks, deployment readiness, and rollback safeguards.

### Frontend and static content

- Use a development preview before deployment: Angular `ng serve` with the project's development configuration, or Astro's development server. Bind previews to loopback on an unused port. Inspect mobile and desktop layouts and exercise changed interactions. A preview may still call production APIs: inspect its environment/proxy configuration and use mocks or test accounts/data for mutating flows. Stop the preview before `saas-ops build`; run the preview, build, and checks one at a time under the caps above.
- Use `scripts/saas-ops build site|admin|docs` to create the production bundle outside the live mount, then verify that candidate with a behavior check. Never run `npm run build` inside a site project: it writes straight into the folder nginx serves.
- Once validation passes, use `deploy <run-id>` to back up and publish the tested bundle and verify the live page/assets. The helper replaces individual files with HTML last, preserves the mount directory, and restores the previous bundle on failure. This is not a whole-site atomic switch. No container restart is needed.
- `dimafx` client files are served directly from the checkout. Prepare and preview those edits in an isolated copy/worktree outside the served directory, then apply the validated files as the deployment step.

### Live deployment map

| Project | Production update mechanism |
|---------|-----------------------------|
| `dimasite` | Helper target `site` publishes to `dimasite/dist/dimasite/browser/`, served by `dimabot-site` |
| `admin` | Helper target `admin` publishes to `admin/dist/admin/browser/`, served by `dima-admin` |
| `dimadocs` | Helper target `docs` publishes to `dimadocs/dist/`, served by `dimadocs` |
| `dimafx` client | `dimafx/` is mounted directly into `dimafx`; client file edits are immediately live |
| `dimabot` | Helper targets `api`, `bot`, `cron`, `embeddings` use `dimabot/docker-compose.yaml`. The `piper` target is retired and fails: the Standard voice runs on the Kokoro server at `KOKORO_TTS_URL`, outside this host |
| `dimafx` server | Helper target `dimafx-server` uses `dimafx/docker-compose.yml` |
| `dimadb` | Helper target `dimadb` uses `dimadb/docker-compose.yaml`; `dimadb/data/` is persistent production data |
| `dima-analytics` | First install uses `ops/bootstrap_analytics.py`; later releases use helper target `analytics` and `dima-analytics/docker-compose.yaml` |
| `dima-hoststats` | Helper target `hoststats` uses `dima-hoststats/docker-compose.yaml`; read-only host/container stats sidecar (holds the Docker socket, see its `AGENTS.md`) |

The static sites have their own Compose files in their project directories. Nginx Proxy Manager fronts them; it does not own their Compose lifecycle. Content updates do not require nginx restarts. Nginx configuration changes require validation and a targeted reload.

Changes limited to repository guidance (such as `AGENTS.md` or architecture Markdown) require documentation checks, not application builds, test containers, or deployment. Published documentation-site content still follows the `dimadocs` preview/build/deploy workflow. In the final report, state what was verified, what was deployed, and any unresolved limitations.

## Subagents and Reviews

These rules apply to every orchestrator, whichever model the owner is talking to. Model names are fixed here; provider and model IDs and option names come from the live T3 `orchestrator_capabilities` catalog, because they differ per machine and change over time. Call it once per thread before the first `delegate_task`, and again after an error or a provider change. Notes on choosing between models: [`orchestrator-notes/README.md`](orchestrator-notes/README.md).

### Setup

- The owner talks to one orchestrator in T3 Code. It plans the work, does small work itself, gives bigger jobs to subagents, checks what they did, and gives the owner one result. The owner has the final word on every decision.
- Since 2026-11-21 agent sessions on this host run as user `dev` (UID 1000, groups `docker` and `kvm`) in full access. Subagents, Claude and non-Claude, run with `runtimeMode: 'full-access'` when the catalog advertises it and the parent session and platform permit it (T3 refuses a child mode broader than its parent's). Never start a Claude session as root with full access or bypassed permissions. Full access loosens no other rule: deleting data, touching other projects, deploying, pushing and publishing still follow this file. If a mode is refused or unavailable, report it and use an authorized supported alternative.

### Team (set by the owner on 2026-11-21; Mythos added 2026-12-06)

| Role | Model | Settings (T3 provider / model on this host) |
|---|---|---|
| Orchestrator | Whoever the owner talks to: Claude Opus 5.5, Claude Fable 5.2, Claude Mythos 5.2, GPT-6.2 Sol or GPT-6.2 Astra | Set by the owner's session |
| Worker | Claude Opus 5.5 | effort `high` or `xhigh` (`claudeAgent` / `claude-opus-5-5`) |
| Worker | GPT-6.2 Sol | `reasoningEffort` `high` or `xhigh` (`codex` / `gpt-6.2-sol`) |
| Main reviewer | Gemini 4 Neon | `thought_level: high` (`antigravity` / `gemini-4-neon`; not `cursor`, see Reviews) |
| Second reviewer | GPT-6.2 Sol | `reasoningEffort: high`, always `serviceTier: priority` (fast mode); when it reviews is under Reviews |
| Documentation | GPT-6.1 Terra | `reasoningEffort: high`; Claude Haiku 5.5 fallback under Documentation Work |
| Research (read-only) | GPT-6 Luna, Claude Haiku 5.5 or a native Claude explorer for routine exploration; GPT-6.1 Terra for source-backed research | Terra on `high`, others to fit the job |

- Claude Fable 5.2, Claude Mythos 5.2 (Fable with cyber capability) and GPT-6.2 Astra are not recommended for subagent work: use them as orchestrators, when the owner talks to them directly, unless the owner asks for one as a subagent. As orchestrators they do work themselves when no subagent is needed and give bigger jobs to Opus 5.5 or Sol workers.
- **UI and UX** are created or changed only by Claude Opus 5.5, or by Claude Fable 5.2 or Claude Mythos 5.2 when the owner talks to it directly. Any other orchestrator (GPT-6.2 Sol, GPT-6.2 Astra) gives even small UI changes to an Opus 5.5 worker. Other models may read, test, review and report on UI code. UI and UX design decisions stay with the Claude agent unless the owner says otherwise.
- Use exactly the model and any settings the owner names for a task. If a model is missing, call `orchestrator_capabilities` again (the owner may have updated), then tell the owner. Never swap in another model quietly.
- When the catalog offers a newer version of a model named here, use it and update every guide that names it (this file, `CLAUDE.md`, `orchestrator-notes/README.md`); keep dated evidence as recorded.
- Set every option explicitly: effort (Sol and Terra default to `low`) and `serviceTier` on every GPT task. Never invent an option or value the catalog does not list: use the closest advertised one and report the gap.

### Quota and fast mode

- `node scripts/agent-limits.mjs` (read-only, about a second) prints the GPT weekly limit, its pace, host load and free memory, and which Sol-review and fast-mode rules apply right now. Run it before a batch of subagents and before a Sol review. The Claude limit has no reading on this host. A reading older than one hour counts as unknown: do not assume there is plenty, and say so when planning a big batch.
- Pace = percent of the limit left ÷ percent of the week left. 1.5 or more: go hard. From 1 up to (not including) 1.5: work normally. From 0.5 up to 1: smaller batches. Under 0.5: only essential work, and tell the owner.
- GPT fast mode (`serviceTier: priority`) costs twice the quota. The Sol reviewer always uses it. Sol workers use `default`; `priority` is allowed, not required, while more than 60% of the weekly GPT limit is left. Every other GPT task (Terra, Luna) uses `default`.
- When the reading is unknown (the script fails, reports no weekly window, or is over an hour old) or a GPT limit is reached now: Sol does not review (Neon reviews alone), Sol workers use `default`, and the report says why. This fallback is the orchestrator's default.
- Subagents use host memory too: check the script's host line (or `free -m`) before a batch, and start no new ones at the limits in Host resource safety rule 6.

### Working with subagents

- Do small changes, and work that needs no subagent, yourself. Build block by block: finish the block the owner asked for and do not start the next one alone.
- The orchestrator integrates the work and owns verification, deployment, commits and the final report under the delivery workflow above. Delegation adds no approval gate. Each change gets one committer: by default the orchestrator, after verifying, because verification here usually needs the `saas-ops` lock. A worker commits only when its brief says so, in its own worktree, after running the checks the brief names.
- Workers that could touch the same files get separate worktrees. Researchers are read-only.
- Every brief says: "Do not end your turn while a command is still running." Subagents do not stop to ask for approval and start no subagents of their own unless told to.
- For GPT/Codex, a brief forbids `rm -rf`, `rm -f`, `git reset`, `git clean`, `git checkout --` and `git restore` in its own shell; Codex asks the owner to approve them even in full access. Temporary files go in `tmp/` inside its worktree (ignored by git, and on disk rather than in RAM-backed `/tmp`), deleted with plain `rm` or `find tmp/<dir> -delete`.
- Antigravity (Neon) has no `auto` mode. Started from a parent in `auto` mode it runs in `auto-accept-edits` and asks the owner to approve every command and tool call, and T3 refuses a child mode broader than its parent's (`full-access` from `auto` is denied). When the parent thread is in full access, pass `runtimeMode: 'full-access'`; otherwise tell the owner the approval prompts are coming and keep the brief to a few combined read-only commands.
- When another session is working on this checkout (its `saas-ops`, build or preview shows in `ps`), message it before building, deploying or committing in a shared area (T3: `t3_thread_list` and `t3_thread_send`; Claude Code also has `ListAgents` and `SendMessage`): say which commit is live and agree who goes first.

### Reviews

- **A reviewer is a coworker, not the boss; the owner is the boss.** Its findings are input, not authority: verify them and decide. You may defend your choice; settle it on evidence (code, reproductions, checks). Tell the owner what you took, what you set aside and why; when you still disagree on something that matters, give both views and let the owner decide.
- Reviewers read and report. They never edit files, deploy, commit or run `scripts/dima-update`. Give them the brief and the code, not your conclusion, and ask them to hunt for problems, not to confirm.
- Review plans before large work, and every non-trivial diff before it is deployed or reported done, even when every check passes. Small changes skip review: they take the fast lane (Production Host & Delivery Workflow → Small changes).
- Gemini 4 Neon reviews every non-trivial change. GPT-6.2 Sol (fast mode) also reviews, with the same brief and without seeing Neon's findings, when **more than 30% of the weekly GPT limit is left, or the weekly reset is less than 24 hours away** (unused quota is lost at the reset). Otherwise Neon reviews alone. `scripts/agent-limits.mjs` prints which case applies.
- If Neon is unavailable, say so in the report; Sol's review still runs under its own rule. If neither reviewer can run, tell the owner and ask before deploying a non-trivial change: an orchestrator default, and the one exception to "proceed without asking" in the delivery workflow and to "delegation adds no approval gate". Never swap in another model for a reviewer unless the owner says so. On this host start Neon through the `antigravity` provider: `cursor` lists it but refused it on 2026-11-21 ("not included in your weekly usage"). Antigravity loads only about the first 24 KiB of this file (Neon's own observation, 2026-11-21), so a Neon brief names any later section it needs, such as the commit policy or Polar billing.
- Each new review round is a new task with the brief, earlier findings and your objections. Fix small findings yourself, without a new delegate.
- Credit reviewers on an `Agent:` line when their review shaped the change.

### Outside services

- Heavy use of our own disposable test services is fine. Outside services (model providers, Twitch, search engines, other sites) get one request at a time, as one person would make them. Tests never send real chat messages or emails, and never create Polar events or payments.

## Agent Commit Policy (Important)

Every change that belongs in git history **must** be committed, by one agent (the orchestrator, or a worker whose brief says to commit; see Working with subagents), signed with real model names and harnesses. Agents that change nothing do not commit.

### Commit Message Format

```
<type>(<area>): <what changed>

<optional body explaining the change>

Why: <reason>
Verified: <checks and results, plus anything not verified>
Agent: <Model> via <harness> (T3 Code); effort=<level>; role=<orchestrator|worker|reviewer|docs|research>
```

- Add one `Agent:` line per agent that wrote, reviewed or researched for the change in a way that shaped it; for a reviewer, say briefly what its review caught.
- Claude agents put the harness's `Co-Authored-By` line after the `Agent:` lines.
- The git author stays the owner's; the `Agent:` lines are the signature.
- Use conventional commit types (`feat`, `fix`, `chore`, `docs`, `refactor`, `test`, `perf`).

### Rules

- **Verify before committing.** Commit only work verified under the workflow above. For changes limited to repository guidance, review the diff, validate referenced paths and commands, and run `git diff --check`; application builds and runtime checks are unnecessary.
- **Other agents' work.** Never stash, reset, overwrite, or commit another contributor's unrelated changes, and never deploy their unfinished work. If their work breaks the build, verify yours in a separate worktree; if that is impossible, the commit message says so and names their work.
- **Commit in one step with named paths**: `git commit -- <paths>` for tracked files; new files need `git add -- <paths> && git commit -- <paths>` in one command. Never stage ahead of time: another session's commit can sweep staged files in (it happened on 2026-11-04). If the commit step fails, fix it and commit at once rather than leaving files staged. Check `git show --stat HEAD` afterwards.
- **Build only your own changes.** `saas-ops build` snapshots tracked and untracked working files, so before building check `git status`: if it shows changes that aren't yours, build from an isolated worktree with `--source-dir` ([ops/README.md → Isolating unrelated working changes](ops/README.md#isolating-unrelated-working-changes)).
- **Commit right after each deploy** (API first), not at the end of the task. Right before `saas-ops deploy`, check that `git log -1` is still the commit you built from and that no newer run of the same target exists; if either changed, rebuild on top (a build from an older HEAD reverted another agent's live work on 2026-10-19).
- Unfinished handoffs say `wip` in the subject and list what still fails.
- No amend, rebase, reset or force-push of recorded work unless the owner asks. Fix mistakes with a new commit.
- **Push only when the owner asks.** The GitHub repository is public, so every push publishes code and commit messages.

## Polar Usage Events (Billing) – Read Before Touching Costs or Credits

Every AI and voice charge reaches Polar as one `ai_usage` event. Its metadata units are easy to mix up, so follow them exactly:

- `_cost.amount`: what the **provider really charged us**, in **cents** (`100` = $1, `0.041` = $0.00041). Polar's cost and profit dashboards read it. Never put our price here.
- `cost`: the same charge in **USD**, exactly as the provider reports it (`0.00041`), so the JSON reads in dollars. The Polar "AI Usage" meter sums it. (Until 2026-11-16 LLM events put cents here; older history mixes units.)
- `credits`: what the **streamer pays** (1 credit = $0.00001). The "AI Credits" meter sums it; plans and credit packs grant it.
  - LLM calls: OpenRouter's `usage.cost` (USD) goes in `cost` as is; × 100 = cents for `_cost`; credits = cents × 1000, so credits follow the real cost 1:1.
  - Voice (TTS): credits are a fixed price per character (`dimabot/src/utils/tts_usage.ts`) that does **not** follow the provider's price or promotions; `_cost`/`cost` still carry the real charge.
  - Fixed-price charges with no provider cost (MCP tools, clip picks, credit grants): no `_cost`; `cost` is our price in USD.
- OpenRouter speech (Fish Drama 3, and Kokoro when it is the Standard voice's fallback) returns only audio plus an `x-generation-id` header; the charge appears at `GET /api/v1/generation?id=…` some 20–60 s later. Those lines wait in MongoDB (`tts_usage_pending`) with their credits already taken locally, and the `tts-usage` cron worker sends the event once the charge is known. Fish's own API reports no charge (list price per UTF-8 byte); the Standard voice on our own Kokoro server (`kokoro-82m/self-hosted`, since 2026-11-24, replacing Piper) costs 0 and parks nothing.
- Polar events cannot be edited or deleted: a wrong event stays wrong, so get it right before shipping.

Code: `dimabot/src/utils/polarsh.ts` (`ingestPolarSHEvent`), `dimabot/src/utils/tts_usage.ts`, `dimabot/src/utils/tts/tts_provider_cost.ts`.

## Documentation Work

- When the active agent or harness provides GPT-6.1 Terra, use GPT-6.1 Terra in **high reasoning/thinking mode** for documentation updates (T3 Code: `delegate_task` with provider `codex`, model `gpt-6.1-terra`, `reasoningEffort: high`, `serviceTier: default`; its default effort is low, so set it explicitly). If Terra is unavailable, use Claude Haiku 5.5 in **high thinking mode** instead (T3 Code: provider `claudeAgent`, model `claude-haiku-5-5`, `effort: high`; its default is medium). Use exactly Haiku 5.5: not Haiku 4.5, and not a generic `haiku` alias that may resolve to an older model. A small wording fix takes the fast lane instead.
- For a broad docs refresh, delegate source-backed audits to separate agents when the harness permits it. Give each agent a non-overlapping set of files and feature sources, stay within the actual concurrency limit, and have one integrator reconcile terminology and English/Spanish parity.
- Delegation does not replace verification. Repository guidance changes need a reviewed diff and `git diff --check`; published `dimadocs` content still needs the docs preview, candidate build, behavior check, deployment, and production verification described above.

## Projects

One git repository, no nested `.git` folders, branch `master` (do not rename it unless asked). Each project keeps its own lockfile.

| Project     | Purpose                              | Tech Stack                  | Key Entry Points                              |
|-------------|--------------------------------------|-----------------------------|-----------------------------------------------|
| `dimabot/`  | Backend API + Twitch bot + workers   | Node.js / TypeScript        | `src/server/index.ts`, `src/server/server.ts`, `src/workers/cron.index.ts` |
| `dimasite/` | Public-facing Angular frontend       | Angular v21 + Signals       | `src/app/app.routes.ts`, `src/styles.css`     |
| `admin/`    | Internal admin panel                 | Angular v21                 | `src/app/app.routes.ts`                       |
| `dimadocs/` | Documentation site (public)          | Astro + MDX                 | `astro.config.mjs`, `src/content/docs/`       |
| `dimafx/`   | Twitch Extension (client + server)   | HTML/JS + Node.js           | `server/src/server.ts`, `panel.html`, `config.html` |
| `dimadb/`   | Internal DB console (Redis first)    | Angular v22 + Node          | `src/app/app.routes.ts`, `server/index.mjs`         |
| `dima-analytics/` | Private observability and resource analytics service | Node.js / Express + PostgreSQL | `src/index.mjs`, `src/store.mjs`, `src/collectors.mjs` |
| `dima-hoststats/` | Read-only host and container stats sidecar | Node.js | `src/index.mjs`, `src/parse.mjs` |
| `dima-rust/` | Historical Rust sources, not built or deployed | Rust | `Cargo.toml` |

- **Rule**: first identify which project owns the feature, then read that project's `AGENTS.md` before editing. Every project above has one; `dimabot/` also has `MCP.md` (MCP architecture and operations) and `ADMIN_CONSOLE.md` (admin console design and activity logging). Root rules in this file win; project guides add detail and never contradict.
- **Rust is retired.** The Rust cron workers were removed on 2026-11-13 because compiling them slowed every cron build; every worker is TypeScript. Do not propose Rust or resume the migration unless the owner asks. Record: [the TypeScript return record](migration-notes/typescript-workers-return.md).

## UI rules for every site

- **Design system: Live First.** Read the `live-first` skill before any dimasite, admin or DimaFX viewer UI work. It is registered for each harness: Claude Code `.claude/skills/live-first/SKILL.md` (source of truth), Codex `.agents/skills/live-first` (symlink to the Claude copy), OpenCode `.opencode/skills/live-first/SKILL.md` (a copy: keep it identical when editing).
- **Mobile first.** `dimasite/`, `admin/` and `dimadocs/` are designed for 320–480px first, then enhanced for tablet and desktop with `min-width` media queries. Check on a phone or in emulation before finalizing desktop.
- **Dark mode first.** Dark is the reference look on every UI surface (`dimasite/`, `admin/`, `dimadocs/`, `dimafx/`): design, review and polish in dark first. Light mode must still be correct and AA-compliant. Every visual check covers both themes, starting with dark. (DimaFX still follows the theme Twitch reports.)
- **Plan-tier styling** uses `plan_tier` (`free|premium|pro`) as the source of truth. Premium = subtle gold, Pro = stronger gold treatment.
- Agents may use Playwright (MCP tools or CLI) to inspect the running application at desktop and mobile viewports.

## Cron Workers

`dimabot/src/workers/cron.index.ts` is the single Node supervisor in `dima-cron`. Its `WORKERS` registry holds every TypeScript worker definition; enabled workers run as child processes outside the Twitch message loop, and a failed child is restarted independently. Redeploying `cron` replaces the container and restarts its entire process tree once; worker PIDs do not survive it.

To add a worker, create `dimabot/src/workers/your-feature.worker.ts` and call `runWorker` from `worker_loop.ts` with the worker's setup, bounded pass, pacing, failure policy, and any needed health probe or watchdog. Register its name, source entry, and compiled entry in `WORKERS`. Verify behavior against the exact candidate. Do not add a second cron container or split cron work into separate containers unless resource isolation is explicitly required.

<a id="scheduling-and-pacing-review-for-worker-migrations"></a>
Pacing: never sleep while ready work remains just to create a cadence. Keep waits only for work that is due in the future, real external rate limits, retry backoff after errors, lease coordination, watchdog recovery and orderly shutdown, and keep batches bounded.

## Demo Videos (marketing/video)

Promo videos are JSON scene scripts rendered frame by frame from the real UI: `cd marketing && npm ci && npm run demo -- <scene> [--vertical|--landscape] [--lang en|es]`. Read [`marketing/video/README.md`](marketing/video/README.md) before writing a scene or a new building block.

- The player is the dimasite route `/mocks/dev/demo` (`dimasite/src/app/features/demo-video/`); the recorder drives it through `window.__dimaDemo`. New scenes that reuse existing building blocks need no site build or deploy; a new building block is a normal dimasite release checked with `ops/checks/demo-player.mjs`.
- Renders run in a capped systemd scope, one at a time, and refuse to start during an Angular/site build. They read the live bundle on loopback and never touch the public site, the API or analytics.
- Videos must show what the product really does: bot wording carries `refs` to its source, captions about plans/costs are checked against the code first, usernames are fictional.
- TTS uses Fish Audio (`marketing/video/voices.json`); export `FISH_AUDIO_API_KEY` for the render only and never write it to disk. Paid models need `--allow-paid-tts`.

---

**This document is the single source of truth for agent navigation across the monorepo.** Update it when project structure or cross-cutting policies change. Project-level `AGENTS.md` files handle domain depth.
