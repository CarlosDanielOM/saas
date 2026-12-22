# Duel widget checks

The Duel arena is available on all plans under `/:streamer/modules/widgets/duel`.
The Dead by Daylight widget remains Premium. Create a private OBS Browser Source URL there (1920 × 1080).
The token lives in the URL fragment. Rotating the link revokes existing sources.
A source counts as active after its authenticated client acknowledges readiness;
presence expires after five seconds if the API/source stops refreshing it.

`!duel @viewer` creates a 30-second challenge (the OBS card counts down). `!duel @streamer` skips the accept step and
starts at once; the streamer may also challenge viewers (normal accept). The streamer's side
fights enraged (`run.enraged`): doubled heavy/special, crit and defense chances, winning about
83% of fights, with an enraged overlay look. A losing streamer is never timed out and no
moderation lookups happen. Only that viewer can accept or
decline. One challenge/battle runs per channel. There is no predetermined winner:
on accept the backend simulates a turn-based battle (`simulateBattle` in
`dimabot/src/duel/model.ts`) with two distinct characters (Knight, Ronin, Mage),
a coin flip for the first attacker, and per-turn rolls for the move (normal 68%,
heavy 24%, special 8%, each with its own damage range) and a 15% chance to steal
the opponent's next turn. When hit by a normal or heavy attack, the defender rolls a
15% chance to use its skill (Knight Shield Wall, Ronin Ghost Step, Mage Arcane
Ward): normals deal 0, heavies lose 80% (`raw` keeps the rolled damage). Specials
still roll the skill but shatter it at full damage. Every attack (specials included) has a 10% crit chance that
doubles the rolled damage before any defense. Instead of attacking, a fighter at
60 HP or less has a 20% chance to heal 25–40 HP (Knight: angel, Ronin: potion, Mage:
green glyphs). Blocking a normal or heavy attack has a 35% chance to chain a combo heal
(same amount, never after a special). Both kinds share 5 charges per fighter, shown under
each HP bar. About 3 in 4 fights last 15–35 s (median ~20 s, ~19% end sooner).
Defenses and heals stop after 24 turns so every fight ends. The first fighter at 0 HP loses. The stored turns drive
the overlay animation and the deadline (last hit + 1.9 s knockout, typically 13–18 s).
The dimasite preview mirrors those numbers in `duel-battle.ts`; keep them in step.
Connected overlays carry the prompt and fight; chat receives the challenge instructions
("@target, @challenger has challenged you… !duel accept / !duel decline", always, since
overlays are often small) and the winner (with
remaining HP) at the deadline. New duels without an enabled, ready source retain
chat prompts and narrate the fight's real specials, heals, crits, defenses, stolen turns
and heavy blows.
Ultimates (`move: 'ultimate'`) are unblockable one-shots with a 2.8 s cinematic: Knight
Divine Judgment, Mage Black Hole, Ronin Blood Moon: Thousand Cuts. From turn 4 on, the
enraged streamer rolls 4% per turn (about 1 in 6 streamer fights) and everyone else 0.2%
(about 1 in 40 fights). The widget and dev mock have an ultimate preview button.
Runs accepted before turn-based battles (no `turns`) still render and announce. Accepted battles finish even if OBS or
the bot disconnects. The cron supervisor runs `duel.worker` independently.

`!duel @domdimabot` (the bot account, `TWITCH_BOT_LOGIN`) also skips the accept step and never posts the
accept/decline instructions: chat-only channels get "@viewer has challenged @domdimabot! The bot accepts. FIGHT!",
overlay channels nothing until the winner. The run stores `bot: 'right'` and the bot always wins with its ultimate
(`BOT_DUEL` in `model.ts`): from turn 4 on each bot turn rolls 80%, so the finisher lands at a random moment (fights
last ~11–15 s). Until then a viewer blow that would knock the bot out leaves it at 1 HP (its next turn is the
ultimate, no stolen turn), a bot blow that would knock the viewer out becomes the ultimate, and the viewer never
rolls an ultimate. Channel rules still set HP, damage and the other odds. A streamer who challenges the bot stays
enraged (and is never timed out). In the bot's own channel the bot is the streamer, so `!duel @domdimabot` there is an ordinary
enraged-streamer fight (owner's decision, 2026-11-15).
The exceptions are the logins in `BOT_DUEL.winners` (`cdom201`, the creator, and `nerfoscar`): the run stores
`victor: 'left'` and the same rule runs reversed, so they always win with an ultimate and the bot never fires one (the
usual winner line, no special text: owner's decision). Every other challenger gets `victor: 'right'`. Bot fights are never tracked (no leaderboard row, no head-to-head); a losing
viewer is timed out only when the channel turned loser timeouts on. Every other duel plays exactly as before.

Battle rules are tunable per channel (`settings.rules`, `DEFAULT_RULES`/`RULE_LIMITS` in
`dimabot/src/duel/model.ts`, mirrored in `dimasite/.../duel/duel-rules.ts`): HP, a damage
percentage, stolen-turn/heavy/special/crit/shield/heal/combo chances, heal charges and amounts,
the streamer's rage multiplier and both ultimate chances (per mille). All numbers above are the
defaults. Damage never scales under 50% (min 1 per hit), so every fight still ends after the
skill limit; runs store `maxHp`/`healCharges` for the arena. The page's "Battle rules" section
warns that the defaults are balanced and shows a live balance check (seeded simulation:
streamer win rate and typical fight length; viewer duels are always 50/50 since both sides
share the rules). Saving custom rules while tracking is on needs a confirm. `configure` keeps
the stored `rules`/`leaderboard`/`rivalries` when an older page leaves them out.

`settings.leaderboard` (K/D board) and `settings.rivalries` (head-to-head) switch separately.
A run is tracked (`run.tracked`) only when it plays on the overlay, uses the default rules and
at least one switch is on; `record` is attached only when rivalries are on. Runs from before
this field count when `mode === 'overlay'`. `GET .../leaderboard` and the `duel-leaderboard`
event carry `status`: `live`, `paused` (custom rules: nothing new counts, the OBS source hides,
old rankings stay) or `off` (source hides). Nothing is deleted when tracking pauses.

Only duels shown on the OBS overlay (`run.mode === 'overlay'`, with a ready source)
are tracked; chat-only duels never are. When such a fight finishes, the worker inserts one
`duel_results` row keyed by the run ID (`dimabot/src/duel/stats.ts`, so retries never
double count) after the winner announcement and timeout, then bumps `statsRevision`.
Overlay runs carry `record` (each side's head-to-head wins before the fight): the arena shows
it big while the fighters enter, then between the health bars, and adds the fight at the
winner reveal. The K/D leaderboard (wins ÷ losses, wins alone while unbeaten; ties to more
wins, then fewer losses; top 10) excludes whoever fought as the enraged streamer. The page
reads `GET /widgets/:id/duel/leaderboard`; the vertical OBS source
`/overlays/duel/:id/leaderboard#token` (500 × 900) shares the duel token and connects with
`view: 'leaderboard'`. It receives `duel-leaderboard` and never fights or readiness.

`settings.quality` picks the overlay look (display only; battles are identical): `low` (the
original arena, default for every channel including ones saved before this field), `medium`
(HD vector remaster), `high` (cinematic vector edition) or `extreme` (Three.js 3D at 30 FPS,
loaded on demand). The arenas live in `dimasite/.../widgets/duel/quality-*` and are chosen by
`app-duel-stage`, used by the OBS overlay and the page preview. Extreme draws its post effects with
real alpha so OBS composites glows over the stream; without WebGL (OBS hardware acceleration off)
it falls back to `high`. Its fighters show who they are: challenger = `comic`, challenged = `dark`, the
enraged streamer = `rage` on either side; models and rebuild steps in
`dimasite/tools/duel-blender/README.md`. `configure` validates the value and keeps it when an older page omits it.

Loser timeouts are off by default (since 2026-11-13; channels created earlier keep their
stored switch). Turned on, they last 60 seconds unless the widget sets 1–1,209,600 seconds. Disabling takes
effect for an accepted battle too. No moderation/provider lookups occur when
it is off. Streamers, editors, and the bot account are never timed out (editors
duel with normal odds; the streamer fights enraged). A losing
moderator's restoration is persisted before demotion and retried after the
configured timeout. Twitch permission errors do not prevent winner delivery.
External effects are claimed before execution to avoid duplicate announcements
or timeouts after a restart; failed/uncertain chat sends are recorded rather than
automatically replayed.

Run each candidate with the helper, private Mongo/Redis, and provider fixtures:

```sh
scripts/saas-ops verify api-RUN --dependency mongo --dependency redis \
  --test-env ops/checks/duel-fixtures/test-env.json \
  --fixtures ops/checks/duel-fixtures --check ops/checks/duel-backend.mjs
# cron: duel-backend.mjs exceeds the candidate's memory next to every worker; use the
# lighter ops/checks/duel-cron.mjs (same flags), which drives the real duel worker.
# Repeat with the bot-RUN and cron-RUN candidates.
scripts/saas-ops verify site-RUN --check ops/checks/duel-widget.sh
# Quality tiers: the widget check plus ops/checks/duel-quality-browser.mjs (picker, OBS per tier).
scripts/saas-ops verify site-RUN --check ops/checks/duel-quality.sh
# The 3D arena's own check (widgets/duel/quality-extreme/verify.mjs) exceeds the 300 s limit in full;
# run DUEL_CHECK=full against the candidate bundle served on loopback.
```

The backend check exercises command acceptance, quiet overlays, real-time
winner deadlines, fallback narration, settings validation/concurrency, private
OBS authorization/readiness/revocation, no-timeout mode, configured duration,
moderator restoration in a fresh worker, provider failure handling, and battle
invariants/odds over 2,000 simulated fights, overlay-only idempotent result tracking,
head-to-head on rematches, leaderboard sources and K/D ranking. All
provider requests are intercepted; no production data or Twitch messages are used.
The browser checks cover dark/light at 320/390/1280 pixels, English/Spanish,
WCAG AA, free Duel access and Premium DBD gating, full-access admins, uncertain-save retries, conflicts,
local previews, transparent OBS challenge/fight/winner/idle/disconnect states, the
rivalry display and the leaderboard tile, link and OBS source.
Browser dependencies default to the host's `/opt/saas-browser-tools` installation.
