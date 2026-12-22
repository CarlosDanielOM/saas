# Duel 3D assets (Blender)

Source for the extreme-quality duel's fighters (Knight, Mage, Ronin) and moon-gate arena.
The runtime is `src/app/features/widgets/duel/quality-extreme/`; the outputs are in
`public/assets/duel3d/` and are committed.

## Looks

A fighter's look says who they are in the duel (`lookOf()` in `duel-claude-3d-looks.ts`):

| Look | Who | Style |
|---|---|---|
| `comic` | challenger (left) | violet, painted cel shading, ink lines |
| `dark` | challenged (right) | amber, realistic dark fantasy |
| `rage` | the enraged streamer, on either side | crimson boss form, heat glow and embers |

All three share the skeleton, stances and weapons' sizes, so every move fits every look. The shapes
come from `build(character, palette)` (which reads the look from `DUEL_LOOK`); the materials from `duel_looks.py`.

## Rebuild

Requires Blender 5.x (Cycles; about 1 min per fighter on this server's CPU) and Node (for `npx`).
Per look:

    cd dimasite/tools/duel-blender
    blender -b --factory-startup -P build_duel.py -- --look dark      # duel_dark.blend + cloth.json (15 s)
    blender -b duel_dark.blend -P bake_web.py -- --look dark          # raw GLBs in renders/raw/
    ./optimize.sh dark_knight.glb dark_mage.glb dark_ronin.glb        # compressed into public/assets/duel3d

`--only knight` limits the bake to one fighter. `-- --arena` instead of `--look` exports
`duel_arena.glb` (from `duel_dark.blend`). `optimize.sh` reads the raw files, so sizes can be
tuned without baking again. The `.blend` files and `renders/` stay local (git-ignored). Stills:
add `--render --samples N` to `build_duel.py`.

| File | What |
|---|---|
| `duel_geo.py` | three.js-style primitives (lathe, taper tube, extrude, rounded box…) authored in three space, converted to Blender Z-up |
| `duel_sculpt.py` | smooth organic forms: muscles, faces, hands, folds |
| `duel_fighters.py` | joint tree, cloth drape, blades and crests, stance poses + leg IK |
| `duel_bodies.py` | shared anatomy, the knight, and `build()` |
| `duel_robes.py` | the mage and the ronin |
| `duel_looks.py` | the materials of each look |
| `duel_arena.py` | arena: platform, flagstones, rune inlays, gate, pillars, banners, braziers, shards |
| `duel_materials.py` | arena materials, shared shader pieces, sky world |
| `build_duel.py` | meshes, armatures, lights, stills, `cloth.json` |
| `bake_web.py` | reduces the meshes, bakes materials to PBR textures, builds the shells, exports the GLBs |
| `optimize.sh` | smaller textures, compressed geometry (EXT_meshopt_compression + quantization) |

## What the runtime expects

Fighters (`{comic,dark,rage}_{knight,mage,ronin}.glb`): one skinned body on an armature whose bones use the
duel's joint names: `root hp sp ch nk hd sR eR wR sL eL wL tR kR aR tL kL aL wp`, plus

- `bk` (mage spellbook) and `o0 o1 o2` (mage orbs, children of `wp`): moved every frame;
- `gb` / `gh` (ronin gourd on the belt / in the off hand) and `sh` (ronin sheathed hilt):
  shown or hidden by the pose (the runtime collapses a hidden bone to a point);
- `wp` itself is hidden while the ronin's katana is sheathed;
- `cl*` cloth chains, described in `cloth.json` under `look_character` (parent joint, chains, drape parameters and the
  rest wind the strip was draped with).

Joint bones must sit where the runtime joints are at rest (`duel-claude-3d-rig.ts`,
`skeleton()`); props carrying a rotation keep it on a child node so the bone itself is
unrotated. The runtime re-parents each bone under its joint at load, using the exported rest
pose (not the inverse bind matrices, which quantization rescales).

Materials: each GLB embeds its own colour, emission and AO/roughness/metal maps, plus a normal map
for `dark` and `rage` (`comic` is flat on purpose; the runtime adds its cel shading). The mage also
has `glass` (vials) and `runes` (hem band, on a second UV set so the runtime can scroll it).

`shell`: a second, lighter skinned mesh of the same fighter without UVs. The runtime draws it back
faces only, pushed outwards, as the ink outline, and lets it cast the shadow instead of the body.

Cloth is thin and double-sided. Collapsing it makes the two sides poke through each other, so
`solidify()` marks it with the `thin` attribute, the reduction leaves it alone, and `CLOTH` in
`duel_sculpt.py` sets how fine its grid is. Only solid parts are collapsed.

Arena (`duel_arena.glb`): one atlas material for the static set; `Arena_Floor` (its ORM feeds
the mirror's relief); `Arena_Runes` (lit at runtime by the rune floor's color and pulses);
`Arena_BannerCloth` with `_sway`/`_seed` attributes and `Arena_Shards` with `_cx _cy _cz _si`
(center and index), both animated in vertex shaders; `Arena_Gate` turns about (0, 3.7, -4.6).
The sky, corona, flames, mist, light shafts and motes are runtime shaders.

## Budget

Per fighter: about 42k triangles for the body, 18 to 27k for the shell, 1.0 to 1.5 MB to download. The
arena is 1.9 MB. A duel has two fighters: about 170k triangles in OBS and 70 MB of textures on the
graphics card. An OBS overlay is transparent, so it never loads the arena.

When a channel uses the extreme tier, the idle overlay downloads all nine fighters (12.5 MB) one
at a time into the browser's cache. A duel parses only its own two, the library keeps the last
four parsed, and the graphics card holds only the two that are fighting.
