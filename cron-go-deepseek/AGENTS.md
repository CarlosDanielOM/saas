# dimacron Agent Guide

Isolated DeepSeek-only native Go experiment porting dima-cron. No release, no production wiring.

## Ownership and Baseline

- The owner chose DeepSeek only, including reviews.
- Comparison baseline is commit `bb6f4075`: `dimabot/src/workers/` plus transitive shared helpers. Read each ported source before implementing it.
- Follow `CONTRACT.md` when present. If baseline behavior and the contract disagree, stop and flag the mismatch to the parent.

## Porting Rules

- Native Go only: no JS bridge, no shelling out to Node, no dummy jobs. Port real behavior.
- Strings are UTF-8 native Go strings. Never emulate UTF-16. Choose bytes or runes deliberately per operation and test both, including multibyte input.
- Factor every reusable behavior into separate shared files or packages, mirroring `dimabot/src/functions/`. No duplicate clients or helpers.
- Use typed interfaces at dependency boundaries. Pass `context.Context` through every I/O call with deadlines or cancellation; do not spawn unbounded goroutines.
- Preserve wire, data, environment, retry, and observability contracts: collection and field names, JSON shapes, env var names and fallback units, retry counts, backoff, timeouts, log fields, health signals.
- Fail honestly. Never silently approximate. Document every unported or divergent behavior, with baseline reference, in `CONTRACT.md` or the handoff.

## Testing and Isolation

- Tests use strictly isolated fakes and disposable fixtures created via the parent harness only.
- No production data, secrets, or live services; never connect to real Mongo, Valkey, Twitch, or billing endpoints.
- The parent owns `go test` and all validation. While unassigned to tests, workers may use only `gofmt` and static inspection: no builds, tests, dependency changes, or fetches.
- Go toolchain lives at `/root/saas/tmp/cron-go-lab/go/bin/`. Module is `dimacron` (Go 1.25.0); current dependencies are pinned in `go.mod`. Do not add dependencies without parent approval; the parent runs `go mod tidy`.

## Workflow Boundaries

- Do not run Docker, services, subagents, deployments, git writes, or network fetches. Do not end a turn while any command is running.
