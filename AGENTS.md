# SaaS Workspace Agent Guide

**This is the root navigation document for the entire monorepo.** All agents must read this file first. It holds every shared rule; `CLAUDE.md` imports it (`@AGENTS.md`) and adds only Claude-specific notes, so change shared rules here, never in a copy. Sections are ordered by importance: Codex loads only the first `project_doc_max_bytes` of the AGENTS.md files on its path (32 KiB by default; this host's `~/.codex/config.toml` raises it to 96 KiB since 2026-11-21), and that budget is shared with the subfolder's own `AGENTS.md` (`dimasite/AGENTS.md` is about 17 KB). So the mandatory rules come first and reference material last; keep it that way, and keep this file under about 64 KiB.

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

This checkout is on the live production server: 16 CPU cores, about 31 GB RAM, and no swap. Overload crashed live services on 2026-11-07 and 2026-11-13; the host runs the bot, API, overlay websockets, cron workers, databases, and embeddings server.

1. Run only one heavy job at a time across the task. Heavy jobs include Angular/Astro builds and dev servers (`ng build`, `ng serve`, `saas-ops build`, `saas-ops preview`), Docker image builds, `saas-ops verify`, Playwright/Chromium, ffmpeg batches, and large test suites. Never start one while your own preview, watch build, or browser is running; stop the preview before `saas-ops build`.
2. Before each heavy job, check `uptime`, `free -m`, and `ps -eo pid,etime,pcpu,rss,args --sort=-pcpu | head`. If load average is above about 8, available memory is below about 8 GB, or another agent's build, preview, or browser is running, wait or finish with what you have; do not stack jobs. `/tmp` is RAM-backed tmpfs; large scratch files consume memory.
3. Cap browser checks, local builds, and `saas-ops build|verify|preview site|admin|docs` with `systemd-run --user --scope --quiet -p MemoryMax=<N>G -p CPUQuota=<P>% nice -n 10 <command>`. Agents run as user `dev` since 2026-11-21: the system scope (without `--user`) needs root and fails with "Access denied", while the user scope applies the same memory and CPU caps. Default to 2G and 200% for browser checks, and 6G and 400% for local Angular builds and site/admin/docs build, verify, and preview commands (a capped `saas-ops build site` finishes in about 80 seconds). Children inherit the cap; exceeding it kills the capped command. `saas-ops` caps only test containers, not these host processes. Use one browser instance and no parallel Chromium workers.
4. Never use watch mode such as `ng build --watch`. Stop dev servers, browsers, watchers, and background jobs before finishing, handing off, or on interruption. When taking over or resuming a task, first find and stop that task's leftover preview, build, or browser by PID with SIGTERM. A background `saas-ops preview` ignores SIGINT: find it with `ss -ltnp | grep :<port>` or `ps -eo pid,args | grep 'saas_ops.py preview'`, then run `kill -TERM <pid>` on the `saas_ops.py preview` process so its normal cleanup removes the copy. Do not use `pkill -f`, which can kill your shell.
5. Delegated agents and reviewers are read-only unless their brief explicitly assigns a build or check. Only one agent in a task may run heavy jobs at a time.
6. If load exceeds 16, available memory falls below 4 GB, or cron workers log `Cron worker process exited`, immediately stop your own heavy processes and report the overload. Never kill another agent's or a production process.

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

1. Identify affected services from the implementation and its consumers, then inspect their Dockerfiles, commands, mounts, and dependencies.
2. Build a candidate image with a unique temporary tag and run a disposable container using the intended runtime command. Use a separate test configuration, private test network, disposable data, and mocks or test dependencies as needed. Bind any preview ports to `127.0.0.1` on unused ports. Limit CPU/memory as described in Host resource safety above.
3. Do not blindly reuse production Compose configuration for testing: it contains fixed container names, production networks, credentials, and volumes. A different Compose project name alone does not isolate those resources. Test containers must not consume live queues, run duplicate bots/workers, mutate production databases, send real messages, or trigger billing/webhooks. Inspect initialization side effects before starting them.
4. Check startup/readiness and exercise the changed behavior, including relevant failure cases. A successful image build or a container that stays running is not sufficient functional verification. For example, a TTS custom-ID change should exercise synthesis with supported custom IDs and invalid/missing IDs using disposable fixtures. If runtime verification is blocked, report the specific gap; do not label a build-only check as a passed runtime test or deploy an unverified change.
5. Stop and remove task-owned test containers, networks, and disposable volumes after testing, including after failures. Remove temporary images when no longer needed. Never use broad Docker prune commands or remove unrelated resources.
6. After checks pass, use `scripts/saas-ops deploy <run-id>` to preserve the previous production image/configuration and recreate only the selected service with the exact tested image. Do not rebuild a different image during deployment. Check readiness, recent logs, and a scoped production smoke test. If deployment introduces a regression, use the run's rollback command and report the failure.

### Cron worker verification scope

Fully verify each new or changed worker against the exact candidate image. Retest existing workers only when their code, a relevant dependency, or shared runtime behavior can affect them; a shared image alone does not establish impact. Scope regression checks to the identified impact and explain the connection before expanding coverage; this is not an approval gate. After replacement, check startup and health for every existing worker. Preserve isolated behavior checks, deployment readiness, and rollback safeguards.

### Frontend and static content

- Use a development preview before deployment: Angular `ng serve` with the project's development configuration, or Astro's development server. Bind previews to loopback on an unused port. Inspect mobile and desktop layouts and exercise changed interactions. A preview may still call production APIs: inspect its environment/proxy configuration and use mocks or test accounts/data for mutating flows. Stop the preview before `saas-ops build`; run the preview, build, and checks one at a time under the caps above.
- Use `scripts/saas-ops build site|admin|docs` to create the production bundle outside the live mount, then verify that candidate with a behavior check.
- Once validation passes, use `deploy <run-id>` to back up and publish the tested bundle and verify the live page/assets. The helper replaces individual files with HTML last, preserves the mount directory, and restores the previous bundle on failure. This is not a whole-site atomic switch.
- `dimafx` client files are served directly from the checkout. Prepare and preview those edits in an isolated copy/worktree outside the served directory, then apply the validated files as the deployment step.

### Live deployment map

| Project | Production update mechanism |
|---------|-----------------------------|
| `dimasite` | Helper target `site` publishes to `dimasite/dist/dimasite/browser/`, served by `dimabot-site` |
| `admin` | Helper target `admin` publishes to `admin/dist/admin/browser/`, served by `dima-admin` |
| `dimadocs` | Helper target `docs` publishes to `dimadocs/dist/`, served by `dimadocs` |
| `dimafx` client | `dimafx/` is mounted directly into `dimafx`; client file edits are immediately live |
| `dimabot` | Helper targets `api`, `bot`, `cron`, `embeddings` use `dimabot/docker-compose.yaml`; `cron` builds the TypeScript worker image. The `piper` target is retired (Piper removed 2026-11-24; the Standard voice runs on the Kokoro server at `KOKORO_TTS_URL`, outside this host) |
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

### Team (set by the owner on 2026-11-21)

The worker, reviewer, UI, Fable/Astra and Grok/MiniMax rules are the owner's decisions of 2026-11-21; the documentation row is the owner's earlier rule. The research row comes from the owner's Dima Agent guide (merged 2026-11-21), and all effort and option values are the orchestrator's defaults.

| Role | Model | Settings (T3 provider / model on this host) |
|---|---|---|
| Orchestrator | Whoever the owner talks to: Claude Opus 5.5, Claude Fable 5.2, GPT-6.2 Sol or GPT-6.2 Astra | Set by the owner's session |
| Worker | Claude Opus 5.5 | effort `high` or `xhigh` (`claudeAgent` / `claude-opus-5-5`) |
| Worker | GPT-6.2 Sol | `reasoningEffort` `high` or `xhigh` (`codex` / `gpt-6.2-sol`) |
| Main reviewer | Gemini 4 Neon | `thought_level: high` (`antigravity` / `gemini-4-neon`; not `cursor`, see Reviews) |
| Second reviewer | GPT-6.2 Sol | `reasoningEffort: high`, always `serviceTier: priority` (fast mode); when it reviews is under Reviews |
| Documentation | GPT-6.1 Terra | `reasoningEffort: high`; Claude Haiku 5.5 fallback under Documentation Work |
| Research (read-only) | GPT-6 Luna, Claude Haiku 5.5 or a native Claude explorer for routine exploration; GPT-6.1 Terra for source-backed research | Terra on `high`, others to fit the job |

- Claude Fable 5.2 and GPT-6.2 Astra are not recommended for subagent work: use them as orchestrators, when the owner talks to them directly, unless the owner asks for one as a subagent. As orchestrators they do work themselves when no subagent is needed and give bigger jobs to Opus 5.5 or Sol workers.
- Grok, MiniMax and the old GPT-led capability ladder (Luna → MiniMax → DeepSeek → Grok → Sol → Astra) no longer apply.
- DeepSeek V4.1 Flash has no fixed role yet; the owner will decide where it fits. Interim default (the orchestrator's, not the owner's): read-only research at `high` or `max`, with each outcome recorded in the orchestrator notes.
- **UI and UX** are created or changed only by Claude Opus 5.5, or by Claude Fable 5.2 when the owner talks to it directly. Any other orchestrator (GPT-6.2 Sol, GPT-6.2 Astra) gives even small UI changes to an Opus 5.5 worker. Other models may read, test, review and report on UI code. UI and UX design decisions stay with the Claude agent unless the owner says otherwise.
- Use exactly the model and any settings the owner names for a task. If a model is missing, call `orchestrator_capabilities` again (the owner may have updated), then tell the owner. Never swap in another model quietly.
- When the catalog offers a newer version of a model named here, use it and update every guide that names it (this file, `CLAUDE.md`, `orchestrator-notes/README.md`); keep dated evidence as recorded.
- Set every option explicitly: effort (Sol and Terra default to `low`) and `serviceTier` on every GPT task. Never invent an option or value the catalog does not list: use the closest advertised one and report the gap.

### Quota and fast mode

- `node scripts/agent-limits.mjs` (read-only, about a second) prints the GPT weekly limit, its pace, host load and free memory, and which Sol-review and fast-mode rules apply right now. Run it before a batch of subagents and before a Sol review. The Claude limit has no reading on this host. A reading older than one hour counts as unknown: do not assume there is plenty, and say so when planning a big batch.
- The pacing rules below (one-hour expiry, pace bands, 60% worker fast-mode line) come from the owner's Dima Agent guide, merged 2026-11-21; the 30% Sol-review rule is the owner's own decision for this project.
- Pace = percent of the limit left ÷ percent of the week left. 1.5 or more: go hard. From 1 up to (not including) 1.5: work normally. From 0.5 up to 1: smaller batches. Under 0.5: only essential work, and tell the owner.
- GPT fast mode (`serviceTier: priority`) costs twice the quota. The Sol reviewer always uses it. Sol workers use `default`; `priority` is allowed, not required, while more than 60% of the weekly GPT limit is left. Every other GPT task (Terra, Luna) uses `default`.
- When the reading is unknown (the script fails, reports no weekly window, or is over an hour old) or a GPT limit is reached now: Sol does not review (Neon reviews alone), Sol workers use `default`, and the report says why. This fallback is the orchestrator's default.
- Subagents use host memory too: check the script's host line (or `free -m`) before a batch, and start no new ones at the limits in Host resource safety rule 6.

### Starting a subagent

- Background work, models from another provider than the orchestrator's, workers that need explicit settings, and workers that need an isolated worktree go through T3 `delegate_task`. A native same-provider subagent tool is only for short same-provider work the orchestrator waits on that needs no extra settings.
- Do not poll a running delegate. Follow the `next` it returns, and cancel delegates you no longer need with `task_cancel`.
- Antigravity (Neon) has no `auto` mode. Started from a parent in `auto` mode it runs in `auto-accept-edits` and asks the owner to approve every command and tool call, and T3 refuses a child mode broader than its parent's (`full-access` from `auto` is denied). When the parent thread is in full access, pass `runtimeMode: 'full-access'`; otherwise tell the owner the approval prompts are coming and keep the brief to a few combined read-only commands.
- Run work in parallel only on independent scopes. Workers that could touch the same files get separate worktrees.
- Subagents run no heavy job (builds, previews, browsers, `saas-ops`) unless their brief assigns one; only one agent runs heavy jobs at a time (Host resource safety rule 5).
- When another session is working on this checkout (its `saas-ops`, build or preview shows in `ps`), message it before building, deploying or committing in a shared area (T3: `t3_thread_list` and `t3_thread_send`; Claude Code also has `ListAgents` and `SendMessage`): say which commit is live and agree who goes first.

### Orchestrator duties

- Do small changes, and work that needs no subagent, yourself. Delegate when it makes bigger work faster or better. Do not delegate recursively.
- A subagent's report is not proof. Read its diff and run the relevant checks before accepting it.
- Build block by block: finish the block the owner asked for and do not start the next one alone.
- The orchestrator integrates the work and owns verification, deployment, commits and the final report under the delivery workflow above. Delegation adds no approval gate.

### Writing a brief

- Give the goal, the files the subagent owns, the facts it needs, what it must not touch, how to verify, and what to send back. Fix the outside contract and leave the inside to the worker.
- Always say: "Do not end your turn while a command is still running."
- For GPT/Codex, forbid `rm -rf`, `rm -f`, `git reset`, `git clean`, `git checkout --` and `git restore` in its own shell; Codex asks the owner to approve them even in full access. Temporary files go in `tmp/` inside its worktree (ignored by git, and on disk rather than in RAM-backed `/tmp`), deleted with plain `rm` or `find tmp/<dir> -delete`.
- Subagents do not stop to ask for approval. Within the brief they make reasonable choices and report them. They start no subagents of their own unless told to.
- Give reviewers the brief and the code, not your conclusion, and ask them to hunt for problems, not to confirm.

### Workers and researchers

- Workers report what changed (diff or commit hash), the checks they ran with results, anything left unverified, and whether the docs need an update.
- Each change gets one committer. By default that is the orchestrator, after verifying, because verification here usually needs the `saas-ops` lock: workers hand back a diff. A worker commits only when its brief says so, in its own worktree, after running the checks the brief names.
- Researchers are read-only. They start at this file and the owning project's `AGENTS.md`, and return short findings with file paths or sources.

### Reviews

- **A reviewer is a coworker, not the boss; the owner is the boss.** Its findings are input, not authority: verify them and decide. You may defend your choice; settle it on evidence (code, reproductions, checks). Tell the owner what you took, what you set aside and why; when you still disagree on something that matters, give both views and let the owner decide.
- Reviewers read and report. They never edit files, deploy, commit or run `scripts/dima-update`.
- Review plans before large work, and every non-trivial diff before it is deployed or reported done, even when every check passes. Small changes skip review: they take the fast lane (Production Host & Delivery Workflow → Small changes).
- Gemini 4 Neon reviews every non-trivial change. GPT-6.2 Sol (fast mode) also reviews, with the same brief and without seeing Neon's findings, when **more than 30% of the weekly GPT limit is left, or the weekly reset is less than 24 hours away** (unused quota is lost at the reset). Otherwise Neon reviews alone. `scripts/agent-limits.mjs` prints which case applies.
- If Neon is unavailable, say so in the report; Sol's review still runs under its own rule. If neither reviewer can run, tell the owner and ask before deploying a non-trivial change: an orchestrator default, and the one exception to "proceed without asking" in the delivery workflow and to "delegation adds no approval gate". Never swap in another model for a reviewer unless the owner says so. On this host start Neon through the `antigravity` provider: `cursor` lists it but refused it on 2026-11-21 ("not included in your weekly usage"). Antigravity loads only about the first 24 KiB of this file (Neon's own observation, 2026-11-21), so a Neon brief names any later section it needs, such as the commit policy or Polar billing.
- Each new review round is a new task with the brief, earlier findings and your objections. Fix small findings yourself, without a new delegate.
- Credit reviewers on an `Agent:` line when their review shaped the change.

### Outside services

- Heavy use of our own disposable test services is fine. Outside services (model providers, Twitch, search engines, other sites) get one request at a time, as one person would make them. Tests never send real chat messages or emails, and never create Polar events or payments.

### Lessons we paid for

- Every non-trivial change gets a review, even when all checks pass. In a 2026-11-20 comparison in the owner's Dima Agent project, three builds of one job passed the same 141 checks and only the review separated them. Same-family reviewers go easy on their own family's code.
- A stand-in model sends tidy arguments; the real one does not. A new AI tool is not verified until the real model has used it once.
- Codex raises approval prompts for commands it considers destructive even in full access, so briefs forbid them.
- Stacked heavy jobs crashed production on 2026-11-07 and 2026-11-13.
- A build from an older HEAD reverted another agent's live work (2026-10-19), and staging ahead of time let another session sweep files into its commit (2026-11-04).

## Agent Commit Policy (Important)

Every change that belongs in git history **must** be committed, by one agent (the orchestrator, or a worker whose brief says to commit; see Workers and researchers), signed with real model names and harnesses. Agents that change nothing do not commit.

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

### Example (illustrative)

```
feat(admin): Servers tab shows worker restarts

Why: the owner could not see which cron worker kept restarting.
Verified: admin candidate passed servers-tab.mjs (restart count, empty state, dark/light, phone/desktop); live page checked after deploy. Not verified: a real restart burst.
Agent: Claude Opus 5.5 via claude-code (T3 Code); effort=xhigh; role=orchestrator
Agent: Gemini 4 Neon via antigravity (T3 Code); effort=high; role=reviewer (missed empty state)
Agent: GPT-6.2 Sol via codex (T3 Code); effort=high; role=reviewer (stale count after refresh)
```

### Rules

- **Verification required before commit**: An agent **must not** create a commit unless the changes have been verified to compile and run without errors introduced by *their own work*.
  - Follow the production workflow above: use isolated builds/runtime checks before deployment. For changes limited to repository guidance, review the diff, validate referenced paths/commands, and run `git diff --check`; application builds and runtime checks are unnecessary. Published documentation-site content still requires its preview/build/deploy checks.
  - If the project has tests, at minimum ensure the changed code paths do not introduce new failures.
- **Multi-agent concurrent work**: When two or more agents are editing the codebase simultaneously and one agent's incomplete changes cause build errors for another:
  - The committing agent should first attempt to verify their changes in a separate worktree/copy. Never stash, reset, overwrite, or commit another contributor's unrelated changes. Do not deploy their incomplete work as part of your task.
  - If verification is impossible due to the other agent's work, the commit message **must** explicitly note the known issue and attribute it to the other agent (e.g., "Build currently fails due to parallel work by GPT-6.2 Sol on X feature – will be resolved once that work lands").
  - Never commit broken code and blame "the other agent" without clear documentation.
- **Commit in one step with named paths**: `git commit -- <paths>` for tracked files; new files need `git add -- <paths> && git commit -- <paths>` in one command. Never stage ahead of time: another session's commit can sweep staged files in. If the commit step fails, fix it and commit at once rather than leaving files staged. Check `git show --stat HEAD` afterwards.
- **Build only your own changes.** `saas-ops build` snapshots tracked and untracked working files, so before building check `git status`: if it shows changes that aren't yours, build from an isolated worktree with `--source-dir` ([ops/README.md → Isolating unrelated working changes](ops/README.md#isolating-unrelated-working-changes)).
- **Commit right after each deploy** (API first), not at the end of the task. Right before `saas-ops deploy`, check that `git log -1` is still the commit you built from and that no newer run of the same target exists; if either changed, rebuild on top.
- Unfinished handoffs say `wip` in the subject and list what still fails.
- No amend, rebase, reset or force-push of recorded work unless the owner asks. Fix mistakes with a new commit.
- **Push only when the owner asks.** The GitHub repository is public, so every push publishes code and commit messages.
- Always commit when the change is complete and verified (or the multi-agent exception is documented).
- Never leave uncommitted work that belongs in the monorepo history.
- Use conventional commit types (`feat`, `fix`, `chore`, `docs`, `refactor`, `test`, `perf`).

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

- When the active agent or harness provides GPT-6.1 Terra, use GPT-6.1 Terra in **high reasoning/thinking mode** for documentation updates (T3 Code: `delegate_task` with provider `codex`, model `gpt-6.1-terra`, `reasoningEffort: high`, `serviceTier: default`; its default effort is low, so set it explicitly). If Terra is unavailable, use Claude Haiku 5.5 in **high thinking mode** instead (T3 Code: provider `claudeAgent`, model `claude-haiku-5-5`, `effort: high`; its default is medium). Use exactly Haiku 5.5: not Haiku 4.5, and not a generic `haiku` alias that may resolve to an older model.
- For a broad docs refresh, delegate source-backed audits to separate agents when the harness permits it. Give each agent a non-overlapping set of files and feature sources, stay within the actual concurrency limit, and have one integrator reconcile terminology and English/Spanish parity.
- Delegation does not replace verification. Repository guidance changes need a reviewed diff and `git diff --check`; published `dimadocs` content still needs the docs preview, candidate build, behavior check, deployment, and production verification described above.

## Monorepo Structure

This workspace is a **single git repository** (`saas/`) containing eight existing application projects and the `dima-rust/` Rust project. There are no nested `.git` folders. Run repository operations from the relevant checkout root; use isolated worktrees/copies when required by the production workflow above.

- Each application subproject manages its own `package.json` and `package-lock.json`; `dima-rust/` uses Cargo manifests and a tracked `Cargo.lock`.
- Root `.gitignore` explicitly allows per-project lockfiles.
- Branch policy: `master` (do not rename without explicit request).

## Project Map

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
| `dima-rust/` | Historical Rust library and worker sources | Rust | `Cargo.toml`, `src/lib.rs`, `src/workers/`, `src/bin/` |

### Rust migration status

The Rust cron workers were retired on 2026-11-13 because compiling them slowed every cron build. Every worker definition now uses TypeScript under the Node supervisor. `dima-rust/` remains as historical reference pending the owner's decision; its worker, supervisor, and binary sources are not built or deployed by cron, and its library utilities were not used in production. Do not resume the paused migration without user direction. See [the TypeScript return record](migration-notes/typescript-workers-return.md).

**Rule**: When asked to make a change, first identify which project owns the feature, then read that project's `AGENTS.md` (if present) before editing.

## Reuse-First Discovery

Before implementing data-dependent features or functions that may duplicate existing behavior, search and trace the relevant collectors, schemas, registries, events, workers, caches/aggregations, APIs/services, and their callers. Record which existing sources are reusable and the specific gap that remains. Prefer direct reuse or a safe extension before adding a parallel path. A derived read model or rollup is appropriate when it serves a distinct query need and reuses existing data. A dedicated function is appropriate when adapting an existing path would be too coupled or costly; where real logic overlaps, consider a small modular shared core. Do not force a universal abstraction, and do not add a confirmation gate for this discovery or routine reuse decision.

## Where to Edit – Quick Reference

**Backend (dimabot)**:
- HTTP routes: `dimabot/src/server/routes/**/*.route.ts`
- Route registration: `dimabot/src/server/server.ts`
- WebSocket events/contracts: `dimabot/src/server/websocket.ts`
- MCP architecture and operations: `dimabot/MCP.md`
- Bot commands/handlers: `dimabot/src/commands/**`, `dimabot/src/handlers/**`, `dimabot/src/functions/**`
- Cron workers: `dimabot/src/workers/*.worker.ts` (register in `cron.index.ts`)

**Frontend (dimasite)**:
- Pages/components/services: `dimasite/src/app/**`
- **Design system: Live First (OC3c)** — agents must read the `live-first` skill before any dimasite UI work. It is registered for each harness: Claude Code `.claude/skills/live-first/SKILL.md` (source of truth), Codex `.agents/skills/live-first` (symlink to the Claude copy), OpenCode `.opencode/skills/live-first/SKILL.md` (copy — keep identical when editing)
- Production references: landing `/`, tip `/tip/:streamer`, dashboard `/:streamer/dashboard`, auth layout
- Global design tokens + shared utilities: `dimasite/src/styles.css`
- Component-scoped styles: `*.component.css` (encouraged for page-level or reusable blocks)
- Route guards: `dimasite/src/app/guards/**`
- i18n: `dimasite/src/assets/i18n/{en,es}.json`

**Admin Site**:
- Pages/services: `admin/src/app/**`
- Owner-only API routes: `dimabot/src/server/routes/admin_site/*.route.ts`
- Activity logging: `dimabot/src/utils/activity_log.ts`; see `dimabot/ADMIN_CONSOLE.md` for the console design and rules.
- Internal-only tooling and moderation interfaces
- **Design system: Live First** — read the `live-first` skill (section "Admin site") before any admin UI work; tokens + shared primitives in `admin/src/styles.css`

**Documentation**:
- MDX content: `dimadocs/src/content/docs/**/*.mdx`
- Config + styling: `dimadocs/astro.config.mjs`, `dimadocs/src/styles/`

**Twitch Extension**:
- Extension server: `dimafx/server/src/**`
- Extension UI (panel/config): `dimafx/panel.html`, `dimafx/config.html`, `dimafx/*.css`, `dimafx/*.js`

## API Contracts – How to Stay Current

**Do not** rely on static documentation in this file for endpoint shapes.

- All HTTP routes are defined in `dimabot/src/server/routes/**/*.route.ts`.
- Route mounting and middleware order live in `dimabot/src/server/server.ts`.
- WebSocket contracts are in `dimabot/src/server/websocket.ts`.

**Always read the source** for the most up-to-date request/response shapes, authentication requirements, and error formats. The envelope convention `{ error, message, status, data }` is used across most endpoints.

## Per-Project Agent Guides

Each major project now contains its own `AGENTS.md` for domain-specific rules:

- `dimasite/AGENTS.md` – Angular patterns, design system, component guidelines, styling details, hybrid CSS policy.
- `dimabot/AGENTS.md` – Backend architecture, command patterns, worker guidelines, API entry points.
- `dimabot/MCP.md` – MCP architecture and operations.
- `admin/AGENTS.md` – Internal admin panel patterns and access control.
- `dimadocs/AGENTS.md` – Astro + MDX documentation authoring guidelines.
- `dimafx/AGENTS.md` – Twitch Extension client/server patterns.
- `dimadb/AGENTS.md` – Internal DB console (single Node container, Angular CSR).
- `dima-analytics/AGENTS.md` – Private analytics service, data scopes, retention, and first-install workflow.
- `dima-hoststats/AGENTS.md` – Read-only host/container stats sidecar and its Docker socket boundary.
- `dima-rust/AGENTS.md` – historical Rust library and worker reference, and resource limits for any separately authorized Rust work.

Root rules in this file always take precedence. Project-specific files add detail, never contradict.

## Cron Workers Architecture (Important)

`dimabot/src/workers/cron.index.ts` is the single Node supervisor in `dima-cron`. Its `WORKERS` registry contains 29 TypeScript worker definitions; enabled workers run as child processes outside the Twitch message loop. A failed child is restarted independently.

Redeploying `cron` replaces the container and restarts its entire process tree once. A release does not replace unrelated Compose services; worker PIDs do not survive a cron replacement.

### When to Create a Worker

Create a new `*.worker.ts` when the task meets **any** of these criteria:

- It runs on a schedule (periodic, not per-message).
- It performs heavy or blocking work that would add **100–200 ms+ latency** to chat responses if run inline (e.g., embedding generation, large DB migrations, external API calls with variable latency).
- It must survive bot restarts or be retried independently.
- It needs its own isolated error handling and restart policy.

**Examples of current workers**:
- `follow_ledger.worker.ts` – maintains follow relationship ledger
- `stream_analytics.worker.ts` – aggregates stream metrics
- `stream_memory.worker.ts` – processes chat memory embeddings (heavy; would block message handler)
- `follow_defense.worker.ts` – raid/follow attack detection
- `temporary_roles.worker.ts` – expires temporary moderator/VIP roles
- `timer.worker.ts` – command timers and countdowns
- `activation-reminder.worker.ts` – email activation reminders

### How to Add a New Worker

Create `dimabot/src/workers/your-feature.worker.ts` and call `runWorker` from `worker_loop.ts` with the worker's setup, bounded pass, pacing, failure policy, and any needed health probe or watchdog. Register its name, source entry, and compiled entry in `WORKERS` in `cron.index.ts`. Verify behavior against the exact candidate. Do not add a second cron container.

### Scheduling and pacing review for worker migrations

Before freezing a worker migration, inventory every loop sleep, per-item delay, batch cooldown, polling interval, retry backoff, and lease wait in the source and candidate. Discuss each pause with the user in the context of the requested migration: state what it protects, whether work is ready or future-due, and decide to keep, remove, or change it before source freeze. This is part of the migration review, not a new approval gate or reconfirmation requirement for changes the user has already authorized.

Document the reason for each retained wait. Keep batches bounded and scheduling fair; yield between units or batches where needed. Preserve waits for genuinely future-due work, real external rate limits, retry/backoff after errors, lease coordination, watchdog recovery, and orderly signal/shutdown behavior. Do not sleep while ready work remains merely to create an artificial cadence. Prove both idle/future-work waiting and continued progress with a normal-mode backlog test that checks readiness and per-pass counts, so an empty or full count is not mistaken for ready work. Record these decisions and the backlog evidence in the migration note.

**Do not** split cron work into separate containers unless resource isolation is explicitly required.

## Frontend Architecture Notes (dimasite)

- Modern Angular v21: standalone components (default), signals, `input()`/`output()` functions, `computed()`, `inject()`.
- Signal-based i18n via `LanguageService` (no external libs).
- Authenticated routes use `AuthenticatedLayoutComponent` + child routes under `/:streamer`.
- Guards: `authenticatedGuard`, `dashboardAccessGuard`, `streamerRouteShapeGuard` (uses `MODULE_CHILDREN` whitelist).
- Theme via `ThemeService` (light/dark/system) + `data-theme` attribute.

### Frontend Deploy (no container rebuild needed)

After validating a requested change to `dimasite/src/**`, use the agent helper from the repository root:

```bash
scripts/saas-ops build site
# Use the exact run ID printed by build and a check for the changed behavior:
scripts/saas-ops verify site-<run-id> --check <behavior-script>
scripts/saas-ops deploy site-<run-id>
```

The `dimabot-site` nginx container bind-mounts `dimasite/dist/dimasite/browser/` directly to `/usr/share/nginx/html`. A direct `npm run build --prefix dimasite` would write into that live mount; agents use the helper's isolated build and verified publication instead. No container restart is needed. Full details in `dimasite/AGENTS.md` → "Production Build & Deployment".

**Hybrid rendering**: the build prerenders `/` (output `browser/index.html`) and emits `browser/index.csr.html` as the CSR fallback for all app routes. Render modes live in `dimasite/src/app/app.routes.server.ts`. The nginx fallback on the prod host must target `index.csr.html` (see `dimasite/AGENTS.md` → "Required nginx routing rule").

- Plan-tier styling: use `plan_tier` (`free|premium|pro`) as source of truth. Premium = subtle gold, Pro = stronger gold treatment.
- **Responsive priority**: All site projects (`dimasite/`, `admin/`, `dimadocs/`) follow a **mobile-first** approach. Design for 320–480px base, then enhance for tablet/desktop. Use `min-width` media queries. Test on real mobile devices or emulation before finalizing desktop.
- **Theme priority: dark mode first**: Dark mode is a first-class citizen and the priority theme for all UI surfaces (`dimasite/`, `admin/`, `dimadocs/`, `dimafx/`). Design, review and polish in dark first; light mode must still be correct and AA-compliant, but dark is the reference look. Every visual check covers both themes, starting with dark. (DimaFX still follows the theme Twitch reports.)
- **Visual verification**: When checking frontend design or layout, agents may use Playwright through its MCP tools or CLI to inspect the running application at desktop and mobile viewports.

## Styling Policy (Updated – Hybrid Approach)

**Goal**: Keep global `styles.css` focused on design tokens and truly shared concerns while allowing substantial component/page styles to live in their own files.

**Rules**:

1. **Global `styles.css`** – Only:
   - Design tokens (CSS custom properties)
   - Theme variables (light/dark)
   - Global resets, typography, layout primitives
   - Shared utility classes used across many components
   - Plan-tier styling hooks

2. **Component `*.component.css`** – Encouraged for:
   - Page-level layouts and sections
   - Complex reusable components (modals, tables, dashboards)
   - Any styling that would make `styles.css` grow beyond ~3–4k lines of core tokens

3. **Budget awareness**:
   - Angular `anyComponentStyle` budget: 50 kB warning / 100 kB error.
   - If a single component stylesheet exceeds ~800–1000 lines, consider extracting shared pieces into a global partial or a dedicated `shared/` stylesheet.

4. **Migration note**: Large existing component stylesheets (triggers, dimafx, follow-defense, etc.) may remain in place. New work should prefer component-scoped files unless the styles are genuinely global.

## Demo Videos (marketing/video)

Promo videos are JSON scene scripts rendered frame by frame from the real UI: `cd marketing && npm ci && npm run demo -- <scene> [--vertical|--landscape] [--lang en|es]`. Read [`marketing/video/README.md`](marketing/video/README.md) before writing a scene or a new building block.

- The player is the dimasite route `/mocks/dev/demo` (`dimasite/src/app/features/demo-video/`); the recorder drives it through `window.__dimaDemo`. New scenes that reuse existing building blocks need no site build or deploy; a new building block is a normal dimasite release checked with `ops/checks/demo-player.mjs`.
- Renders run in a capped systemd scope, one at a time, and refuse to start during an Angular/site build. They read the live bundle on loopback and never touch the public site, the API or analytics.
- Videos must show what the product really does: bot wording carries `refs` to its source, captions about plans/costs are checked against the code first, usernames are fictional.
- TTS uses Fish Audio (`marketing/video/voices.json`); export `FISH_AUDIO_API_KEY` for the render only and never write it to disk. Paid models need `--allow-paid-tts`.

---

**This document is the single source of truth for agent navigation across the monorepo.** Update it when project structure or cross-cutting policies change. Project-level `AGENTS.md` files handle domain depth.
