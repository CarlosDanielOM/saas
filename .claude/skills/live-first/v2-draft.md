# Live First v2 (draft, not in force)

**Status (2026-12-22):** only the landing page (`/`, `/es`) uses v2, live by the owner's decision. For every other page `SKILL.md` beside this file is still the rule: do not restyle anything else to v2 until the owner adopts it. The owner rejected both v2 dashboard mocks; the real dashboard stays as it is.

## What the owner said

| Shown | Verdict | So |
|---|---|---|
| v2 landing | "Beautiful"; likes it "because it is colorful and inviting" | Colour and a warm welcome are the point of v2 |
| Dashboard mock 1: hairline lists, stat tabs, one-hue bars | "AI slop" | Grey, flat and generic is not professional, it is empty |
| Dashboard mock 2: streams as towers, raids as crowds, games as cartridges, credits as a battery | "Too cartoonish, too childish, not professional" | Drawings sell the product; they do not belong where people work |

**The rule: colourful and inviting everywhere, cartoon only on the stage.** The landing may show a drawn world because a visitor is meeting us. The app is the streamer's workplace: same colours, same type, same warmth, no scenery.

## Why a v2

v1 got the UX right and the look too even. What it still does well stays word for word (see "Kept from v1"). What it gets wrong:

1. **Everything is the same card.** Border, shadow, gradient and radius on every block means nothing stands out. The landing reads like a dashboard.
2. **It has no face.** Dima, the one thing nobody else has, is a small logo in the corner.
3. **The colour is generic.** Blue-grey with a violet button is what most dark SaaS sites look like.
4. **One treatment for every page.** A landing page has to be remembered; a settings page has to get out of the way. v1 gives both the same treatment.
5. **Tokens are copied into each page.** 53 production style files declare their own `--tile` (counted 2026-12-21), and they have drifted: 12 still use the older dark `--muted` and 8 the older light one, the landing page and the app shell among them.
6. **The skill is one 463-line file** that mixes design rules, API notes, admin routes and Twitch rules, so every agent loads all of it for any page.

## The idea: one signal, three settings

DomDimaBot takes something said in chat and makes it happen on stream. That is the picture behind the design: **a signal goes out from Dima.**

**The signal** is concentric rings, the same shape as the waves over Dima's head. It appears at three sizes and always means "live, or just happened":

| Size | Where | What it means |
|---|---|---|
| Dot | Status chips, nav, rows | This is live now |
| Ring | Step numbers, avatars of live channels, one pulse after an action | This is active, or it just worked |
| Field | Behind Dima on a public hero or closing section | Dima is talking |

Never use rings as wallpaper. No live state, no action and no Dima means no rings.

**Three settings** share the same tokens, type and controls:

| | Stage | Workspace | Form |
|---|---|---|---|
| Pages | Landing, login, download, compare, error pages | Dashboard, module hub, analytics, usage and credits | Module and settings pages, admin, DimaFX |
| Ground | Full-width colour fields that change by section | One ground colour, with colour on the blocks that matter most | One ground colour |
| Dima | Large, reacting to what the visitor does | Small: a greeting, an empty state, a success. Never the frame for data | Small: page header, empty states, the assistant |
| Drawings | The stage scene, ink outlines, drawn stream objects | None | None |
| Type | Display sizes, weight 800 | One large number or sentence per screen, the rest calm | v1 sizes, weight 750 for titles |
| Layout | Each section has its own shape | Blocks differ in size and colour by importance | v1 patterns: compact header, setup strip, dense rows, save bar |
| Job | Be remembered, get the login | Say how the channel is doing and what to do next | Answer the question, offer the next step |

A page has one setting. Stage is proven by the live landing. **Workspace is a direction, not a proven design:** no dashboard has been approved yet, so show the owner a mock before building one.

**What makes a workspace page inviting without drawings:**

- **Colour with a job.** One or two blocks in solid colour (`--field`, `--voice`, gold for credits), the rest on the ground. Not every block violet, not every block grey.
- **The streamer's own world is the decoration:** their avatar, viewers' avatars, game box art, clip thumbnails, emotes. Real pictures, never drawn stand-ins.
- **Plain sentences first** ("Your best stream this month was Tuesday"), then the number, then the chart.
- **Ordinary, well-made charts:** bars, lines and tables with a named axis, exact values and more than one hue where the data has groups. A number never becomes an object: no towers, crowds, cartridges or batteries.
- **Status in words**, with the red dot for live. No sleeping robot, no night scene.

Two tests before showing it. Would a streamer be happy to have it open during a call with a sponsor? With the logo covered, does it still feel like this product and not a template?

## Rules that replace v1's

**1. Depth comes from tone, not from boxes.** Three steps: `--sunk`, `--ground`, `--raised`. A block gets a fill *or* a hairline, never border + shadow + gradient together. Shadows are only for things that float (dialogs, menus, toasts).

**2. A card has to earn it.** Use a raised surface when the block is one object the person acts on (a plan, an editor, a row they can open). Lists, questions, facts and supporting text sit straight on the ground, split by hairlines and space.

**3. Colours have jobs.**

| Colour | Job | Never |
|---|---|---|
| Violet `--fill` | The one primary action, and the selected state | Decoration |
| Lavender or deep violet `--field` | The ground of a stage section; one key block on a workspace page | Form pages |
| Orchid `--voice` | Anything spoken: voice, chat quotes read aloud | A second button colour |
| Red `--live` | Live now, danger, blocked | Emphasis |
| Gold | Paid plans and credits | Warnings on the same screen as prices |
| Green | Working, free, connected | Decoration |

**4. Ink outlines belong to the stage.** The thick `--ink` line is only for Dima, what Dima holds or says, and the drawn stream objects on stage pages. Workspace and form pages never have it, apart from Dima.

**Scene colours** come from the stage: peach `#ffb98a`, cream `#fff0c9`, pink `#f4ccff`, mint `#7fd6c2`, sky `#8fb4ff`, sun `#ffd978`. Use them on stage pages for drawn objects, with ink text, so a page is never violet on violet.

**Selected controls** must stand out from their group by 3:1 in both themes, and axe does not measure it: violet on a dark group is only 1.9:1. In dark use pink `#f3b8ff` with `#2a1036` text, in light `--fill` with white. Add a check for it.

**5. Show the real thing.** A feature is explained by a working piece of it: a command you can change, an alert that plays, a chart with its axis named. No icon + title + sentence cards, and no feature section without a specimen. Sample data is labelled as a sample.

**6. One centrepiece per stage page.** One interactive moment gets the effort; everything around it stays calm. The visitor can use it without logging in, and it shows only what the product really does.

**7. Neighbouring sections never share a layout.** If two sections in a row are both card grids, redesign one. (Form pages: the opposite. Same thing, same place, every time.)

**8. Answer "which one do I need?" before showing prices.** Ask one question in the streamer's terms, then point at the plan that fits, even when that is Free. Every claim is computed. No "most popular".

**9. Motion follows an action.** One ring pulse when something works, plus Dima's reaction. Nothing waits for scroll to become visible. Motion that starts by itself ends within 5 seconds (WCAG 2.2.2). `prefers-reduced-motion` removes all of it.

**10. Every control answers every press.** No slider step that leaves the value the same, no button that does nothing visible. A toggle's name says what pressing it will do ("Switch to light mode"), not the current state. A menu that opens over the page takes the focus and closes when the focus leaves it.

## Tokens

They live in **one shared file** that pages use and never copy. A page may add a token for its own drawing; it never redeclares one of these.

| Token | Dark (reference) | Light | Use |
|---|---|---|---|
| `--ground` | `#120c1f` | `#f6f2fe` | Page |
| `--raised` | `#1e1631` | `#ffffff` | Objects, dialogs, menus |
| `--sunk` | `#0b0714` | `#ebe4fa` | Inputs, code, wells |
| `--fg` | `#f5f1ff` | `#170d2c` | Text |
| `--muted` | `#b9adcf` | `#574b70` | Supporting text |
| `--link` | `#c9b5ff` | `#5b21b6` | Links, accent text |
| `--line` | `rgba(201,181,255,.16)` | `rgba(23,13,44,.13)` | Hairlines |
| `--fill` | `#7c3aed` | `#7c3aed` | Primary, with white text only |
| `--field` | `#2b1a58` | `#c3aeff` | Stage ground, key block |
| `--on-field` | `#d9cdf7` | `#3d2c66` | Supporting text on `--field` |
| `--ring-1/2/3` | `#33206a` `#3d2782` `#4c319f` | `#b7a0ff` `#cdbcff` `#e2d7ff` | Signal field, outside to inside |
| `--voice` | `#45205a` | `#f4ccff` | Spoken things |
| `--spoken` | `#f3b8ff` | `#86198f` | Text accent for spoken things |
| `--ok` / `--gold` / `--danger` | `#86efac` `#fbbf24` `#fca5a5` | `#166534` `#854d0e` `#b91c1c` | Status text |
| `--live` | `#ef4444` | `#ef4444` | Dot and bars, never text |
| `--ink` | `#0b0714` | `#0b0714` | Outline, stream only |

**Contrast (computed 2026-12-21):** every text colour passes 4.5:1 on `--ground`, `--raised`, `--sunk` and `--voice` in both themes. On light `--field`, `--muted` and the status colours fail: use `--fg`, `--on-field`, or put the status in a `--raised` chip. On `--fill`, use white only.

**Type:** Plus Jakarta Sans.

| Step | Size | Weight |
|---|---|---|
| Display number | `clamp(3.4rem, 9.6vw, 7.75rem)` | 800 |
| Stage h1 | `clamp(2.25rem, 4.5vw, 3.75rem)` | 800 |
| Stage h2 | `clamp(1.85rem, 3.6vw, 2.9rem)` | 800 |
| Workspace and form title | `1.5rem` to `2rem` | 750 |
| h3 | `1.25rem` to `1.6rem` | 750 to 800 |
| Body / small | `1rem` / `.875rem` | 400 to 600 |

Commands and code use the system monospace. No uppercase micro-labels above headings.

**Shape:** pill for buttons and chips, `1rem` for wells and inputs, `1.75rem` for large objects.

## Dima

- Dima reacts to something: talks when a message is read, frowns at a scam, holds the stream picture. An idle Dima only blinks.
- Never next to an error the person caused, a payment confirmation, or a destructive dialog.
- One large Dima on screen at a time, and only on stage pages. In the app Dima is small and says hello, helps or celebrates; the data never depends on the drawing.
- Always the drawn SVG. No generated pictures.

## Kept from v1, unchanged

These sections of `SKILL.md` still apply in full: "The two non-negotiables", "Business goals" and "Honest selling", "Module & settings pages" (minus card styling), "Editors and dialogs", "Controls", "Viewer storefronts", "Twitch extension", "Admin site", "Breakpoints", accessibility (WCAG 2.2 AA), i18n in English and es-MX, dark first, and the anti-patterns list.

## Before calling a page done

1. Say the visitor's question out loud. Is the answer on the first screen?
2. Cover the logo. Could this be another bot's page? If so, the centrepiece is too weak.
3. Remove one box. Does anything get harder to understand? If not, leave it out.
4. Check 320, 390 and 1280px, dark then light, by keyboard, with axe. Then what axe misses: 3:1 for selected states, forced colours, wide text spacing, live regions that stay quiet on refresh. `ops/checks/landing-v2.mjs` shows how.

## If the owner adopts it

1. Put the tokens in one shared file per app, with v1's names kept as aliases (`--bg`, `--tile`, `--accent`) so old pages keep working.
2. Split the skill: a short core `SKILL.md`, plus `app-pages.md`, `storefronts.md` (with the extension) and `admin.md`, read only when needed. Update the OpenCode copy.
3. Ship the landing page. **Done 2026-12-21** (`dimasite/src/app/features/landing/`, check `ops/checks/landing-v2.mjs`).
4. Move the other stage pages (login, download, compare, error pages), one at a time, each shown to the owner first.
5. Mock a workspace dashboard and get the owner's yes before touching the app shell or the dashboard. Form pages, admin and DimaFX stay on v1 until then. No big-bang restyle.

Learned while building the landing: put `animation:` rules outside `@media` in component CSS and switch them off under `prefers-reduced-motion: reduce`. In minified builds Angular renames the keyframes but not their uses inside a `@media` block, so nothing moves.

Reference mocks (private to the owner): the landing, "Live First v2" tab of <https://claude.ai/artifact/MKiGtqytiRLiuvZpCvm7qt>; the rejected dashboard, "v2" in <https://claude.ai/artifact/8hYJzyESedH5Hed6Qp63ps> (what not to do).
