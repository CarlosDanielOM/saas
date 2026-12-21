# Logo banners

Animated DomDimaBot logo banners for the offer "Show our logo, get 10% off AI credits": a streamer who keeps one of
these in an Overlay Studio overlay that is live in OBS while their Twitch stream is live pays 10% fewer AI credits
(`dimabot/LOGO_BANNER_DISCOUNT.md`). They are the Studio's `brand-banner` layer: `build.mjs` writes the site module
the Studio and OBS pages draw them from (`dimasite/src/app/features/overlays/brand-banner-art.generated.ts`).

The first round had ten. On 2026-12-21 the owner kept eight and dropped 7 (Aurora Banner) and 9 (Luxe Glass); they
are in git history (`cc954d1b6`). The kept banners keep their first-round numbers.

They use the approved SVG logos: the robot (`dimasite/public/assets/brand/mark.svg`), the outline robot
(`marketing/brand/robot-white.svg`) and the wordmark (`dimasite/public/assets/brand/wordmark-on-dark.svg`).
`lib/parts.mjs` reads them at build time, so the banners follow the files when the logo changes. The robot keeps its
named parts: the eyes (split so one can wink), the antenna tips and the LED button can animate on their own, and so can
the wordmark spark and the "Stream Companion" tagline.

| # | Banner | Design size | Minimum on 1920×1080 |
|---|---|---|---|
| 1 | Neon Sign | 720×200 | 405×113 |
| 2 | Holo Foil Card | 520×210 | 460×186 |
| 3 | Signal Pill | 440×120 | 375×102 |
| 4 | Lower Third Ticker | 960×120 | 740×93 |
| 5 | Arcade CRT | 640×220 | 410×141 |
| 6 | Orbit Sticker | 320×320 | 280×280 |
| 8 | Mascot on Duty | 400×320 | 320×256 |
| 10 | Circuit Flow | 720×220 | 405×124 |

The owner's rule (2026-12-21): the wordmark letters at least 22 px tall on a 1080p canvas (the wordmark at least 12% of
the canvas width); 6 has no wordmark and keeps the same robot size as the others. On other canvases the minimum scales
with the width: `ceil(sceneWidth × minimum / 1920)`, the height from the design's aspect ratio. The table lives in
`BRAND_BANNERS` (`dimabot/src/overlays/widget-contract.ts`); `build.mjs` refuses to build when a banner's `w`, `h`
or `minW` differs from it.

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
node marketing/widgets/logo-banners/build.mjs            # → dist/ (git-ignored) and the site module (checked in)
node marketing/widgets/logo-banners/build.mjs --check    # the site module is current; writes nothing
```

`dist/NN-<id>.html` is one banner as an OBS browser source. `dist/gallery.html` shows all of them over a game-like,
dark, light or busy background, at design or minimum size, with pause and a pick list.

After changing a banner, `lib/parts.mjs` or a logo file, run the build and commit the site module with the change.
The module records a hash of those inputs and of itself, so `node scripts/sync-overlay-widget-contract.mjs --check`
(which saas-ops runs before every site build) fails on a stale or hand-edited copy. The Studio and OBS draw each banner
in a sandboxed frame (`sandbox="allow-scripts"`, `srcdoc`); keep the pages free of timers and `requestAnimationFrame`
(the OBS page reports the frame's box and styles, never anything from inside it).
