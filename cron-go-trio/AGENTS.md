# Production Go cron

Read the root and dimabot guides first. Production runs Go Trio via the cron target. Keep testing isolated. The original TypeScript reference is bb6f4075. Never inspect, search or reuse another Go candidate or its artifacts. Scope every search to the assigned project.

- Stay in your assigned files under cron-go-trio. See CONTRACT.md. Use Go 1.25, native UTF-8 bytes and runes. No UTF-16 emulation, JavaScript bridge, stubs or unimplemented branches.
- Parent owns offline tidy, builds and tests unless your brief explicitly assigns a check. Write offline tests with injected dependencies. Formatting with /root/saas/tmp/cron-go-lab/go/bin/gofmt is allowed.
- No network, fetching, Docker, live services, secrets, subagents, deployment or commits by workers. Temporary files only under the repository's tmp/cron-trio-lab/. No rm -rf, rm -f, git reset, clean, checkout -- or restore. Never end a turn with a command running.
