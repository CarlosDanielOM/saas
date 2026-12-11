# Orchestrator model notes

Read this before choosing between models for a job. The team and every rule live in [`AGENTS.md` → Subagents and Reviews](../AGENTS.md#subagents-and-reviews); this page only records which model fits which job and why. Provider and model IDs come from the live `orchestrator_capabilities` catalog, not from here. Keep this page to about one page: details go in dated files in this folder.

## Choosing a worker (Claude Opus 5.5 or GPT-6.3 Astra)

GPT-6.3 Astra took every role GPT-6.2 Sol held on 2026-12-11 (owner). The evidence below was gathered with Sol unless it says otherwise. One server job on 2026-12-11 (the DiCalendar M1 server in the owner's Di project, same brief for all) had GPT-6.3 Astra match Sol's quality in about 3/4 of the time and 55% of the tokens; low confidence: one job.

| Job | First choice | Why, confidence |
|---|---|---|
| Any UI or UX, however small | Claude Opus 5.5 | Owner rule (2026-11-21): only Claude Opus 5.5, or Claude Fable 5.2 or Claude Mythos 5.2 (added 2026-12-06) when the owner talks to it, creates or changes UI. |
| Server logic with tricky state or concurrency | GPT-6.3 Astra | (Sol's evidence:) Fastest, smallest change to risky code, strictest checks. Opus 5.5 is a sound second and gave the most candid report. Low to medium: one job in the owner's Dima Agent project (2026-11-20, same brief and thinking level for Sol, Opus and Gemini 4 Neon, black-box tests plus a blind review by all three). |
| Multi-file backend integration | GPT-6.3 Astra | Sol (6.1 at the time) led several stateful integrations here in October and November; reviews caught defaults and edge cases before acceptance. Medium for similar work. [History](2026-11-21-routing-history.md) |

## Reviews

- Gemini 4 Neon is the main reviewer: it found the most real defects in the 2026-11-20 comparison, and a second model still found things it missed. Low to medium: one comparison.
- GPT-6.3 Astra is the second reviewer under the quota rule in `AGENTS.md` (since 2026-12-11; no review evidence here yet). Sol's reviews here found a missed TTS queue path and a whitespace bypass of disabled tags (`a761ad09`, 6.1 Sol) and shaped poll snapshot ordering and cancel/claim/delete handling (`5e0bf24c`, 6.1 Sol).
- GPT-6.1 Terra (fast mode) reviews accessibility on non-trivial UI changes: owner's choice on 2026-12-06, because GPT models drive a browser well and Terra is cheap and fast. First review (2026-12-06, skip link + WCAG 2.2 sweep, high, fast mode): found a real keyboard bug the axe sweep missed (the command dialog left focus on the page behind it); one false alarm (it measured the roulette slider's own outline, but the ring is drawn on the thumb); it could not test Overlay Studio because the brief's fixtures did not load it. One task: low confidence.
- Same-family reviewers go easy on their own family's code, which is why the main reviewer is a different family from both workers.
- Gemini 4 Neon as a worker is not on the team. In the 2026-11-20 comparison its build was correct but about 60% larger, added state that one code path forgot to update, and had a loop that could run forever.

## Open: where DeepSeek V4.1 Flash fits

The owner asked on 2026-11-21 to find DeepSeek V4.1 Flash's place. Until then the orchestrator's interim default is read-only research (`high` or `max`); that is not the owner's decision. Give it real bounded research tasks, record each result in a dated file (task, effort, what it got right or wrong, evidence), and propose a role to the owner once there are a few results. Earlier evidence (two scoped Rust utilities, October 2026) predates the Rust retirement and is in the history file.

## How to keep these notes

- One result is not a ranking. Say how many tasks a route rests on.
- Tooling, permission or provider failures are not evidence about a model's quality.
- For each meaningful task, record the date, the job, the model and effort, what it got right, the mistakes the orchestrator corrected, and links to the evidence.
- When the owner changes the team, update `AGENTS.md` first and then this page. Keep dated evidence as recorded, with a note on which model version it was gathered with.

## History

Routing before 2026-11-21 (the GPT-led ladder, Grok, MiniMax, the Astra escalation rule and their evidence) is in [2026-11-21-routing-history.md](2026-11-21-routing-history.md) and the dated files in this folder.
