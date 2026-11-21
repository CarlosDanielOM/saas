# SaaS Workspace — Claude Code notes

@AGENTS.md

`AGENTS.md` (imported above) is the single source of shared rules for every agent, Claude included. This file adds only notes for Claude agents. Never copy a shared rule here; change `AGENTS.md` instead. If the `AGENTS.md` rules are not in your context (for example, an import prompt was declined or the session started in a subfolder), read the `AGENTS.md` beside this file before doing anything else.

## Claude-only notes

- **Subagent tools.** The native `Agent` tool is only for short Claude work you wait on (`run_in_background: false`). Background work, workers that need exact settings, and every non-Claude model go through T3 `delegate_task`. The native `opus`/`haiku` aliases can resolve to older versions: when the version matters, use provider `claudeAgent` with the exact ID (`claude-opus-5-5`, `claude-haiku-5-5`).
- **No full access.** Claude children never run with full access or `bypassPermissions` on this host, because it runs as root.
- **Other sessions.** To coordinate with another session on this checkout, find it with `ListAgents` and message it with `SendMessage`: say which commit is live and agree who releases first.
- **Commits.** Put the harness's `Co-Authored-By` line after the `Agent:` lines.
