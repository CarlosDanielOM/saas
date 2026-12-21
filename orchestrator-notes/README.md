# Orchestrator model notes

Read this before choosing between models for a job. The team and every rule live in [`AGENTS.md` → Subagents and Reviews](../AGENTS.md#subagents-and-reviews); this page only records which model fits which job and why. Provider and model IDs come from the live `orchestrator_capabilities` catalog, not from here. Keep this page to about one page: details go in dated files in this folder.

## Choosing a worker (Claude Opus 5.6 or GPT-6.3 Astra)

| Job | First choice | Why, confidence |
|---|---|---|
| UI or UX | Claude Opus 5.6 | Fable 5.2 and Mythos 5.2 can handle UI directly as orchestrators. GPT-6.3 Astra is the only GPT model allowed to edit UI, limited to fast-lane changes (owner, 2026-12-12). |
| Server logic with tricky state or concurrency | GPT-6.3 Astra | Owner choice. The [earlier comparison](2026-12-11-astra.md) covered the previous worker. |
| Multi-file backend integration | GPT-6.3 Astra | Owner choice. The [integration history](2026-11-21-routing-history.md) predates this model. |

## Reviews

- Gemini 4 Neon is the main reviewer: it found the most real defects in the 2026-11-20 comparison, and a second model still found things it missed. Low to medium: one comparison.
- GPT-6.1 Terra (fast mode) reviews accessibility on non-trivial UI changes: owner's choice on 2026-12-06, because GPT models drive a browser well and Terra is cheap and fast. First review (2026-12-06, skip link + WCAG 2.2 sweep, high, fast mode): found a real keyboard bug the axe sweep missed (the command dialog left focus on the page behind it); one false alarm (it measured the roulette slider's own outline, but the ring is drawn on the thumb); it could not test Overlay Studio because the brief's fixtures did not load it. One task: low confidence.
- Same-family reviewers go easy on their own family's code, which is why the main reviewer is a different family from both workers.

## Performance experiments

The original implementer delivers an efficient feature. Neon can then prototype further gains without delaying publication. Opus 5.6 or GPT-6.3 Astra independently looks for ways to beat Neon. The [follow-up must at least match Neon's verified performance](../AGENTS.md#performance-experiments) while preserving quality (owner, 2026-12-12). In the 2026-11-20 comparison Neon's build was correct but about 60% larger, added state that one code path forgot to update, and had a loop that could run forever.

## Open: where DeepSeek V4.1 Flash fits

The owner asked on 2026-11-21 to find DeepSeek V4.1 Flash's place. Until then the orchestrator's interim default is read-only research (`high` or `max`); that is not the owner's decision. Give it real bounded research tasks, record each result in a dated file (task, effort, what it got right or wrong, evidence), and propose a role to the owner once there are a few results. Earlier evidence (two scoped Rust utilities, October 2026) predates the Rust retirement and is in the history file.

## How to keep these notes

- One result is not a ranking. Say how many tasks a route rests on.
- Tooling, permission or provider failures are not evidence about a model's quality.
- For each meaningful task, record the date, the job, the model and effort, what it got right, the mistakes the orchestrator corrected, and links to the evidence.
- When the owner changes the team, update `AGENTS.md` first and then this page. Keep dated evidence as recorded, with a note on which model version it was gathered with.

## History

Routing before 2026-11-21 (the GPT-led ladder, Grok, MiniMax, the Astra escalation rule and their evidence) is in [2026-11-21-routing-history.md](2026-11-21-routing-history.md) and the dated files in this folder.
