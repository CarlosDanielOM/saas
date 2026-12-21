# Logo banners (proposals)

Animated DomDimaBot logo banners for the planned offer: a streamer who keeps our banner in their Overlay Studio
scene at least at the minimum size, always visible and never covered, gets 10% off credit usage. These pages are
design proposals, not shipped code; the chosen ones become a built-in Studio layer later.

The first round had ten. On 2026-12-21 the owner kept eight and dropped 7 (Aurora Banner) and 9 (Luxe Glass); they
are in git history (`cc954d1b6`). The kept banners keep their first-round numbers.

They use the approved SVG logos: the robot (`dimasite/public/assets/brand/mark.svg`), the outline robot
(`marketing/brand/robot-white.svg`) and the wordmark (`dimasite/public/assets/brand/wordmark-on-dark.svg`).
`lib/parts.mjs` reads them at build time, so the banners follow the files when the logo changes. The robot keeps its
named parts: the eyes (split so one can wink), the antenna tips and the LED button can animate on their own, and so can
the wordmark spark and the "Stream Companion" tagline.

| # | Banner | Design size | Minimum |
|---|---|---|---|
| 1 | Neon Sign | 720×200 | 420 wide |
| 2 | Holo Foil Card | 520×210 | 340 wide |
| 3 | Signal Pill | 440×120 | 300 wide |
| 4 | Lower Third Ticker | 960×120 | 640 wide |
| 5 | Arcade CRT | 640×220 | 400 wide |
| 6 | Orbit Sticker | 320×320 | 180 wide |
| 8 | Mascot on Duty | 400×320 | 240 wide |
| 10 | Circuit Flow | 720×220 | 440 wide |

The minimum sizes are suggestions for a 1920×1080 canvas, where the wordmark stays readable. The real rule needs the
owner's decision.

## Rules every banner follows

- The logo never leaves its spot and never fades below about 55% opacity (the neon flicker), so it is always visible.
- Transparent page, no outside requests (fonts are system fonts; the logo is inline SVG), so it works with
  "Block outside connections".
- A fixed design stage scales to fit any layer box and keeps its aspect ratio.
- Only CSS animations run; the page's JavaScript only does the scaling and the gallery's pause switch.
- Cheap enough to run for hours on a gaming PC: only transform and opacity animate, glows and blends sit on static
  layers, and motion changes in steps on a shared grid (slow motion 15 times a second, quick moments 30), as
  `lib/parts.mjs` explains. Compare changes with `bench.mjs` (CPU per banner, frame-by-frame pictures).
- The stepped pacing uses CSS `linear()` easing (Chromium 113+, OBS 31 and later). OBS 30 (Chromium 103) ignores it
  and runs the same motion smoothly at full frame rate: same look, more CPU than on OBS 31.

## Build and view

```bash
node marketing/widgets/logo-banners/build.mjs            # → marketing/widgets/logo-banners/dist/ (git-ignored)
```

`dist/NN-<id>.html` is one banner as an OBS browser source. `dist/gallery.html` shows all of them over a game-like,
dark, light or busy background, at design or minimum size, with pause and a pick list.
