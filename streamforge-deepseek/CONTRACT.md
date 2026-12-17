# StreamForge Standalone Prototype — Build Contract v1

Authoritative for independent workers. One owner per file; only `CONTRACT.md` is shared. Prototype only: no app code outside the named files.

## 1. Runtime, files, shared namespace

- Must open from `file://.../index.html` in current Chromium/Firefox. No builds, packages, ES modules, workers, network/CDN fonts/icons/remote images, or storage beyond localStorage. Classic `<script src>` order: `store.js`, `icons.js`, `art.js`, `templates.js`, `render.js`, `events.js`, `timeline.js`, `stage.js`, `layers.js`, `inspector.js`, `assets.js`, `files.js`, `shell.js`; `styles.css` linked in `<head>`.
- Owners: `index.html`+`shell.js`; `styles.css`; `store.js`; `icons.js`; `art.js`; `render.js`; `stage.js`; `layers.js`; `inspector.js`; `timeline.js`; `events.js`; `assets.js`; `templates.js`; `files.js`. External QA CLI checks beside the app (`runtime-check.mjs`, `edit-check.mjs`, `files-check.mjs`, `obs-check.mjs`, `visual-check.mjs`, `package.mjs`) test and package it; there is no in-page test script or dynamic test loader. Never edit another owner's file; ask the lead. The only allowed `http` literal is the SVG namespace `http://www.w3.org/2000/svg`, never fetched.
- Scripts are strict IIFEs with no globals except `window.SF`; evaluation defines APIs/modules only. DOM access and state reads happen in `init()`. Never inject user text via `innerHTML`.
- `SF = window.SF = { util, schema, store, bus, modules, render, runtime, events, timeline, stage, layers, inspector, assets, templates, files, shell, test }`.
- `SF.util` (`store.js`): `$(sel,root=document)`, `$$(sel,root=document)`, `uid(prefix)` → unique `prefix_base36`, `clamp(n,min,max)`, `deepClone(v)`, `debounce(fn,ms)`, `formatTime(ms)` → `mm:ss.cc`, `download(name,data,mime)` (Blob + temporary `<a download>`).
- `SF.bus`: `on(type,fn)`→unsubscribe, `off(type,fn)`, `emit(type,detail)`; synchronous, listener errors caught/logged. Events: `project:change {project,reason:"update"|"replace"|"undo"|"redo"|"init",label,source}`, `selection:change {ids}`, `time:change {time,playing}`, `runtime:change {}`, `theme:change {theme}`, `store:saved {at}`, `app:ready {}`, `toast {message,kind:"info"|"ok"|"error"}`.

## 2. `index.html` skeleton (IDs and ownership fixed)

```html
<!doctype html><html lang="en" data-theme="dark"><head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>StreamForge</title><link rel="stylesheet" href="styles.css">
</head><body>
<div id="sf-app" data-tool="select">
  <header id="sf-topbar">
    <div id="sf-brand">StreamForge</div>
    <input id="sf-project-name" aria-label="Project name" maxlength="80">
    <span id="sf-save-state" aria-live="polite"></span>
    <nav id="sf-top-actions" aria-label="Project actions">
      <button id="sf-btn-undo" class="sf-btn icon" aria-label="Undo">↶</button>
      <button id="sf-btn-redo" class="sf-btn icon" aria-label="Redo">↷</button>
      <button id="sf-btn-new" class="sf-btn">New</button>
      <button id="sf-btn-import" class="sf-btn">Import</button>
      <button id="sf-btn-export" class="sf-btn">Export JSON</button>
      <button id="sf-btn-obs" class="sf-btn primary">Export OBS HTML</button>
      <button id="sf-theme-toggle" class="sf-btn icon" aria-label="Toggle color theme">◐</button>
    </nav>
  </header>
  <aside id="sf-left" aria-label="Library">
    <div id="sf-left-tabs" class="sf-tabs" role="tablist">
      <button class="sf-tab" data-sf-tab="assets" role="tab">Assets</button>
      <button class="sf-tab" data-sf-tab="templates" role="tab">Templates</button>
    </div>
    <section id="sf-tab-panel-assets" class="sf-panel" role="tabpanel">
      <button id="sf-asset-upload" class="sf-btn primary">Add image / font</button>
      <input id="sf-asset-file" type="file" multiple hidden
        accept="image/png,image/jpeg,image/webp,image/gif,image/svg+xml,.woff2,.woff,.ttf,.otf">
      <div id="sf-asset-list" class="sf-scroll"></div>
    </section>
    <section id="sf-tab-panel-templates" class="sf-panel" role="tabpanel" hidden>
      <div id="sf-template-list" class="sf-scroll"></div>
    </section>
  </aside>
  <main id="sf-center">
    <div id="sf-stage-viewport" class="sf-checker">
      <div id="sf-stage-scaler"><div id="sf-stage" aria-label="1920 by 1080 overlay scene">
        <div id="sf-scene"></div><div id="sf-overlay"></div>
      </div></div>
    </div>
    <div id="sf-zoom-bar">
      <button id="sf-zoom-out" class="sf-btn icon" aria-label="Zoom out">−</button>
      <button id="sf-zoom-fit" class="sf-btn">Fit</button>
      <button id="sf-zoom-in" class="sf-btn icon" aria-label="Zoom in">+</button>
      <output id="sf-zoom-label">100%</output>
    </div>
    <section id="sf-timeline-panel" aria-label="Timeline">
      <div id="sf-timeline-toolbar" class="sf-row">
        <button id="sf-play-toggle" class="sf-btn icon" aria-label="Play">▶</button>
        <output id="sf-time-readout">00:00.00</output>
        <label class="sf-field inline">Duration <input id="sf-timeline-duration" class="sf-input" type="number" min="500" max="600000" step="100"></label>
        <label class="sf-check"><input id="sf-loop-toggle" type="checkbox"> Loop</label>
        <label class="sf-field inline">Property <select id="sf-key-prop" class="sf-select"></select></label>
        <button id="sf-key-add" class="sf-btn">+ Key</button>
        <button id="sf-key-del" class="sf-btn">− Key</button>
      </div>
      <div id="sf-timeline-body">
        <div id="sf-timeline-ruler"></div><div id="sf-timeline-tracks"></div>
        <div id="sf-playhead" aria-hidden="true"></div>
      </div>
    </section>
  </main>
  <aside id="sf-right" aria-label="Properties">
    <div id="sf-right-tabs" class="sf-tabs" role="tablist">
      <button class="sf-tab" data-sf-tab="inspector" role="tab">Inspector</button>
      <button class="sf-tab" data-sf-tab="layers" role="tab">Layers</button>
      <button class="sf-tab" data-sf-tab="events" role="tab">Events</button>
    </div>
    <section id="sf-tab-panel-inspector" class="sf-panel" role="tabpanel"><div id="sf-inspector" class="sf-scroll"></div></section>
    <section id="sf-tab-panel-layers" class="sf-panel" role="tabpanel" hidden>
      <div id="sf-layers-toolbar" class="sf-row">
        <button id="sf-add-text" class="sf-btn">+ Text</button>
        <button id="sf-add-shape" class="sf-btn">+ Shape</button>
        <button id="sf-add-image" class="sf-btn">+ Image</button>
      </div>
      <div id="sf-layer-list" class="sf-scroll"></div>
    </section>
    <section id="sf-tab-panel-events" class="sf-panel" role="tabpanel" hidden>
      <div id="sf-events-toolbar" class="sf-row">
        <button id="sf-event-add" class="sf-btn">+ Event</button>
        <label class="sf-field inline">Bits <input id="sf-sim-bits" class="sf-input" type="number" min="1" value="100"></label>
        <button class="sf-btn sf-event-sim" data-sf-sim="follow">Follow</button>
        <button class="sf-btn sf-event-sim" data-sf-sim="sub">Sub</button>
        <button class="sf-btn sf-event-sim" data-sf-sim="bits">Bits</button>
      </div>
      <div id="sf-event-list" class="sf-scroll"></div>
      <div id="sf-event-editor" class="sf-scroll"></div>
    </section>
  </aside>
  <div id="sf-toast" class="sf-toast" role="status" aria-live="polite"></div>
  <input id="sf-file-input" type="file" accept=".json,application/json" hidden>
  <dialog id="sf-modal" class="sf-modal"></dialog>
</div>
<script src="store.js"></script><script src="icons.js"></script><script src="art.js"></script>
<script src="templates.js"></script><script src="render.js"></script>
<script src="events.js"></script><script src="timeline.js"></script><script src="stage.js"></script>
<script src="layers.js"></script><script src="inspector.js"></script><script src="assets.js"></script>
<script src="files.js"></script><script src="shell.js"></script>
</body></html>
```

`#sf-stage` is 1920×1080 px, origin top-left, scaled via transform. `#sf-scene` is the output render root; `#sf-overlay` is stage-owned selection chrome above it. In the editor both are `pointer-events:none` except stage handles; `#sf-overlay` takes stage pointer input.

## 3. CSS contract (`styles.css`)

- Tokens on `:root`/`[data-theme="dark"]`: `--sf-bg`, `--sf-panel`, `--sf-panel-2`, `--sf-border`, `--sf-text`, `--sf-muted`, `--sf-accent`, `--sf-accent-2`, `--sf-danger`, `--sf-ok`, `--sf-shadow`, `--sf-radius`, `--sf-space-1..4`, `--sf-font-ui`, `--sf-mono`. `[data-theme="light"]` overrides every color token with AA values. Dark default. No JS colors except scene values.
- Required classes: `.sf-btn` (+`.primary`,`.danger`,`.icon`,`.small`,[disabled]), `.sf-tabs`,`.sf-tab`([aria-selected="true"]), `.sf-panel`,`.sf-scroll`,`.sf-row`,`.sf-field`(+`.inline`),`.sf-label`,`.sf-input`,`.sf-select`,`.sf-textarea`,`.sf-check`,`.sf-range`,`.sf-color`,`.sf-grid-2`,`.sf-section`,`.sf-hint`,`.sf-chip`,`.sf-badge`,`.sf-empty`,`.sf-list`,`.sf-row-item`,`.sf-thumb`,`.sf-toast.is-visible`,`.sf-modal`, `.sf-selection`,`.sf-handle[data-dir]`,`.sf-guide-v`,`.sf-guide-h`,`.sf-marquee`,`.sf-ruler-tick`,`.sf-track`,`.sf-key`,`.sf-playhead`,`.sf-event-row`,`.sf-condition-row`,`.sf-action-row`, `.sf-item`,`.sf-item-text`,`.sf-item-shape`,`.sf-item-image`,`.sf-item-missing`; states `.is-active`,`.is-selected`,`.is-hidden`,`.is-locked`; `[hidden]{display:none!important}`.
- Desktop ≥901px: `#sf-app` 100dvh grid, columns `248px minmax(0,1fr) 320px`, rows `56px minmax(0,1fr)`; topbar full-width; left/center/right row 2 with internal scrolling; center stacks stage viewport (`1fr`), zoom bar, timeline (`220px`). Mobile ≤900px: single-column flow, body scrolls, topbar wraps, stage viewport `min(52vw,42vh)`/min 220px, timeline 200px, `#sf-left` then `#sf-right` full-width keeping tabs. Usable at 320px; touch targets ≥36px, visible `:focus-visible`, reduced-motion query, no horizontal overflow.

## 4. Project schema (`SF.schema`, `store.js`)

IDs match `^(itm|trk|key|evt|cnd|act|img|fnt)_`, unique within project. Fixed 1920×1080 transparent canvas.

```
Project { version:1, meta:{name,width:1920,height:1080,background:"transparent"},
  assets:{images:ImageAsset[],fonts:FontAsset[]}, items:Item[] /* back-to-front */,
  timeline:{duration:number /*500..600000 ms*/,loop:boolean,tracks:Track[]}, events:EventDef[] }
ImageAsset { id,name,mime,dataUrl,width,height }
FontAsset { id,name,mime,dataUrl,family /* SF_<id> */,weight:"400"|"700",style:"normal"|"italic" }
Item { id,type:"text"|"shape"|"image",name,x,y,width,height,opacity /*0..1*/,rotation /*deg*/,
  scaleX,scaleY,hidden,locked, text?:TextStyle, shape?:ShapeStyle, image?:ImageStyle }
TextStyle { content,fontFamily,fontSize,fontWeight /*100..900*/,color,align:"left"|"center"|"right",
  lineHeight,letterSpacing,strokeColor,strokeWidth,shadowColor,shadowBlur }
ShapeStyle { kind:"rect"|"roundRect"|"ellipse"|"diamond"|"star"|"triangle",fill,stroke,strokeWidth,radius }
ImageStyle { assetId:string|null, src:string /*data:image fallback*/, fit:"contain"|"cover"|"fill" }
Track { id,itemId,property:KeyProp,keys:Keyframe[] } // unique per itemId+property
Keyframe { id,time,value,easing:"linear"|"easeIn"|"easeOut"|"easeInOut" }
KeyProp = "x"|"y"|"width"|"height"|"opacity"|"rotation"|"scaleX"|"scaleY"|"fontSize"
EventDef { id,name,enabled,trigger:{type:"follow"|"sub"|"bits"|"manual",minBits:number},
  conditions:Condition[], actions:Action[] }
Condition { source:"variable"|"payload"|"itemText"|"itemVisible",key,op:"eq"|"neq"|"gt"|"gte"|"lt"|"lte"|"contains"|"exists",value }
Action = { type:"setVar",name,op:"set"|"add"|"toggle"|"clear",value }
 | { type:"setItem",itemId,prop:"visible"|"text"|"opacity",value }
 | { type:"animate",itemId,preset:"pulse"|"pop"|"slideIn"|"fadeIn"|"shake",durationMs:number }
 | { type:"showFor",itemId,durationMs:number }
```

Defaults: item `opacity:1, rotation:0, scaleX:1, scaleY:1, hidden:false, locked:false`; text `content:"Text", fontFamily:"system-ui, sans-serif", fontSize:48, fontWeight:700, color:"#ffffff", align:"left", lineHeight:1.2, letterSpacing:0, strokeColor:"#000000", strokeWidth:0, shadowColor:"#000000", shadowBlur:0`; shape `kind:"roundRect", fill:"#7c5cff", stroke:"#ffffff", strokeWidth:0, radius:24`; image `assetId:null, src:"", fit:"contain"`; timeline `duration:30000, loop:true, tracks:[]`; event trigger `minBits:1`. `SF.schema.defaults` exposes these.

`SF.schema`: `VERSION=1`, `KEY_PROPS=[...]`, `newItem(type,patch={})` (IDs; name `"Text"|"Shape"|"Image"`), `newEvent(patch={})`, `blankProject()`, `normalizeProject(raw)` → valid deep clone or throws readable-path `Error` before mutation. Fill omitted optionals; require version 1; reject unknown types/enums, non-finite numbers, non-data asset URLs, duplicate IDs, dangling references; clamp duration; drop unknown root keys.

## 5. Store, selection, history (`store.js`)

- Keys: `streamforge.v1.project`, `streamforge.v1.ui` (`{theme}`), session zoom `streamforge.v1.zoom`. Autosave debounce 300 ms plus `pagehide`/`beforeunload` flush. Corrupt storage → default + backup under `streamforge.v1.project.corrupt` + error toast.
- `init()` loads saved project or `schema.blankProject()`; `isFresh()` true only with no valid saved project. `get(): Project` (do not mutate outside mutators), `getSelection(): string[]`, `setSelection(ids, mode="replace"|"add"|"toggle")` (existing IDs; emits only on change).
- `update(label, mutator, {coalesceKey=null,history=true,source="store"}={})`: deep-clone, run `mutator(draft)`; on throw abort and rethrow. Else normalize, push undo snapshot unless `history:false` or same `coalesceKey` within 600 ms (`endCoalesce()` resets), clear redo, commit, prune selection, emit `project:change`, autosave. Always emits.
- `replaceProject(project,{label="Replace",source="store",history=true}={})`: normalize, optional undo push, commit, clear selection, autosave, reason `"replace"`. `undo()/redo()/canUndo()/canRedo()`: 100 snapshots max, reasons `"undo"|"redo"`, prune selection. `flush()`, `getSavedAt()`, emit `store:saved`; quota failure keeps memory state + error toast. UI never emits `project:change`; every commit normalizes.

## 6. Module lifecycle and APIs

Each module registers `SF.modules.<name> = { init() }` (sync/async). `shell.js` awaits `ORDER=["store","templates","events","timeline","render","stage","layers","inspector","assets","files"]` on `DOMContentLoaded`, defines `SF.ready` (resolves after shell binding), sets `<html data-sf-ready="1">`, and emits `app:ready`. If any module is missing or its `init()` throws (or shell binding fails), `shell.js` sets `<html data-sf-ready="error">`, shows a visible startup error naming the failed module(s), does not emit `app:ready`, and still resolves `SF.ready`. Shell binds tabs (`aria-selected`, sibling panel `hidden`), topbar actions, project-name input, theme toggle, shortcuts, save-state text, toast rendering (also via `SF.shell.toast(message,kind)`, 2.5 s hide), and `SF.test`. Modules bind only their mounts and communicate via bus/store.

- **templates.js**: owns `#sf-template-list`. `list()`→`[{id,name,description,swatch:[hex,...]}]`; `createDefault()`→clone of default project (`"aurora-observatory"`, name `"Aurora Observatory"`); `apply(id="aurora-observatory")` replaces project with template content/assets via history, clears selection; `init()` applies default with history false only if `store.isFresh()`. Four original presets minimum: default + `"gilded-greenhouse"`, `"neon-tide"`, `"lantern-theater"`. Each is premium, layered, with original inline-SVG artwork assets (no remote URLs), ≥8 items, text, decorative frame/ornaments, illustrated focal art; default also has a follower alert card, a sample `showFor` event with a `setVar` action and condition example, and one keyframed motion track. Cards `.sf-template-card[data-template-id]` with thumbnail, name, description, `[data-template-action="apply"]`.
- **render.js**: defines `SF.runtime.renderScene`; owns `#sf-scene`. `request()` coalesces one rAF; `draw()` calls `SF.runtime.renderScene(#sf-scene, project, timeline.getTime(), performance.now(), events.getState())`. Subscribes to `project:change`, `time:change`, `runtime:change` → request; initial draw in `init()`. Never touches overlay/editor selection.
- **events.js**: defines runtime `trigger`/`advance`; owns `#sf-event-list`, `#sf-event-editor`, `#sf-events-toolbar`. API: `getState()` (live RtState), `reset()` (new state at t=0, emit `runtime:change`; also on init and project replace/undo/redo), `advance(timeMs,nowMs=performance.now())`→`runtime.advance`, `simulate(type,payload={})` triggers at current time/now then emits `runtime:change` once (toast fired names / none matched), `triggerEvent(eventId,payload={})` bypasses trigger type but checks enabled+conditions, `createEvent()`, `updateEvent(id,patch)`, `removeEvent(id)`, `duplicateEvent(id)` (via store.update). Rows `.sf-event-row[data-event-id]` with enabled checkbox, editable name, edit/duplicate/delete buttons; editor edits trigger, conditions, actions with add/remove controls; commits coalesced. Simulate reads `#sf-sim-bits`; payload defaults follow `{user:"Viewer"}`, sub `{user:"Viewer",tier:"1000",months:1}`, bits `{user:"Viewer",amount:Number(#sf-sim-bits.value)||100}`, manual `{user:"Viewer"}`.
- **timeline.js**: owns `#sf-timeline-*`, `#sf-play-toggle`, `#sf-time-readout`, `#sf-key-*`, `#sf-playhead`. API: `getTime()`, `setTime(ms,{emit=true}={})` (clamp, emit `time:change`), `play()`, `pause()`, `toggle()`, `isPlaying`, `addKeyframe(itemId,property)`, `removeKeyframe(itemId,property,timeMs,tolerance=17)`, `render()`. rAF clock (~60 Hz) updates time (loop wraps modulo duration; non-loop stops/pauses at duration), calls `events.advance(time,now)`, emits `time:change` then `runtime:change` once. Subscribes `project:change`/`selection:change`; replace resets time 0. `#sf-key-prop` options from `KEY_PROPS` (fontSize only for text). Pointer scrub on ruler/tracks; keys snap 1/30 s unless Alt; drag `.sf-key[data-key-id]` horizontally (coalesced). Duration input clamps and clamps/dedupes keys to duration; loop checkbox updates project. Key add uses resolved value at playhead; missing base prop ignored+toast. Tracks shown for selected items else all; `.sf-track[data-item-id][data-property]`, `.sf-key[data-key-id]`; click selects key locally.
- **stage.js**: owns `#sf-stage-viewport`, zoom bar, `#sf-overlay`, stage transform. Drag moves selected visible unlocked items (delta/zoom; Shift axis-lock; Alt no snap). Single selection shows 8 `.sf-handle[data-dir="nw|n|ne|e|se|s|sw|w"]`; resize min 8px, Shift aspect; locked/multi hide handles. Click selects topmost bounding-box hit (Shift toggles); empty click clears; empty drag draws `.sf-marquee` selecting intersections. Snap threshold `8/zoom` px to canvas edges/center and other items' edges/centers; show `.sf-guide-v/.sf-guide-h`. Commit via `store.update` coalesced per gesture, `endCoalesce()` on pointerup; Escape restores gesture-start snapshot. Zoom 0.1–2; Fit on init/button; buttons ×1.25; Ctrl/Cmd+wheel zooms at pointer; space-drag/middle-drag pans scroll; update `#sf-zoom-label`. Redraw overlay on selection/project/time changes, skipping hidden. Pointer capture + `touch-action:none`; controls are real buttons.
- **layers.js**: owns `#sf-layer-list` and add buttons. Rows reverse paint order: `.sf-layer-row[data-item-id]` with name (rename input), type icon, lock/hide toggle buttons (`aria-pressed`, `data-layer-action="lock"|"hide"`), up/down/duplicate/delete (`data-layer-action`). Click/Shift-click selects; row drag or up/down reorders `items`; duplicate offsets 24px, `"… copy"`. Add buttons create centered `schema.newItem` (text 520×90, shape 220×220, first image asset else toast), select it. Delete/duplicate skip locked items with warning. Public `deleteSelected()`, `duplicateSelected()`, `nudgeSelected(dx,dy)` for shortcuts. Re-render on project/selection, preserving focused rename.
- **inspector.js**: owns `#sf-inspector`. No selection → project info (fixed 1920×1080 transparent canvas, counts, hint). Multi → count/hint. Single → labeled fields: name, x, y, width, height, opacity 0–100→0..1, rotation, scaleX, scaleY, plus text content/style (font select includes project fonts + `system-ui, sans-serif`, `Georgia, serif`, `"Courier New", monospace`), shape kind/fill/stroke/width/radius, image asset select/fit. `.sf-color` inputs; no gradient editing. Clamp numbers. Commit with `store.update(...,{source:"inspector",coalesceKey})`. Ignore own-source changes while focus is inside; rebuild on selection/type/external change. Locked → disabled fields + status. Label every control.
- **assets.js**: owns `#sf-asset-list`, upload button, `#sf-asset-file`. `list()`, `addImage(file)`/`addFont(file)` (data URLs; ≤5 MB/image, ≤1 MB/font, project assets ≤4 MB else toast/reject; images capture dimensions; font `family="SF_<id>"` loaded via `FontFace` into `document.fonts`; persist via store). `insertImage(assetId)` adds centered image preserving aspect, max 720×480. `remove(id)` blocked with toast if referenced. Rows `.sf-asset-row[data-asset-id]` with preview/name, Insert (images), Delete. Re-render on project change; SVG only via `<img>`.
- **files.js**: owns `#sf-file-input` change (import). `exportJSON(project?)`, `downloadJSON()`, `importJSON(text)` (parse+normalize+`store.replaceProject` with history & selection clear; throws with no mutation if invalid; UI catches/toasts), `newProject()` (apply default template), `buildOBS(project?)`, `downloadOBS()` (`<slug(name)>.obs.html`). Shell wires topbar buttons. No `eval`/`Function` on project data.
- **shell.js**: boot, tabs, topbar calls, project name (coalesced `meta.name`, sync when unfocused), shortcuts, `SF.shell.toast`, `SF.test`. Shortcuts (ignored in inputs/textarea/select/contenteditable except Escape): Mod+Z undo, Mod+Shift+Z/Mod+Y redo, Mod+S downloadJSON, Delete/Backspace deleteSelected, Mod+D duplicateSelected, arrows nudge 1px (Shift 10), Escape clear selection/cancel drag, Space toggle play, `0` fit, `+`/`-` zoom, Mod+Enter downloadOBS. Theme stored in `streamforge.v1.ui`, default `"dark"`.

## 7. Shared runtime and OBS export

`SF.runtime` functions are closure-free: only parameters, inner declarations, standard globals (`Math`, `Object`, `Array`, `JSON`, `Number`, `String`, `Boolean`, `Set`, `Map`), and `root.ownerDocument`; never reference `SF`, module locals, `window`, storage, outside helpers, or `this`. Editor and export must behave identically.

- `createState(project, nowMs=0)` → `{vars:{},fired:string[],overrides:{[itemId]:{visible?,text?,opacity?}},timers:{itemId,prop,prev,until}[],anims:{itemId,preset,start,until}[]}`; `fired` records event IDs without dedupe.
- `trigger(project, type, payload={}, timeMs=0, nowMs=0, rt)` → fired event IDs. Skip disabled/mismatched triggers (`bits` needs `payload.amount >= minBits`). Conditions AND: `variable`=`rt.vars[key]`, `payload`=`payload[key]`, `itemText`=effective text, `itemVisible`=effective visibility (`override.visible ?? !item.hidden`); numeric comparison when both numeric, string otherwise, `contains` stringifies, `exists` checks non-null/undefined. Actions in order: `setVar` (`set|add|toggle|clear`); `setItem` writes override (`text`/`opacity` validated); `animate` appends anim `start=nowMs, until=nowMs+durationMs`; `showFor` stores prior `visible` override in timers, sets `visible=true`, schedules restore. Push fired ID last.
- `advance(project, timeMs, nowMs, rt)` → remove expired anims; expired timers restore prior override (delete `visible` when `prev` undefined). No events auto-fire.
- `renderScene(root, project, timeMs, nowMs, rt)` → reconcile/rebuild `root` with `.sf-item[data-sf-item-id=id]` boxes in item order, 1920×1080 absolute. Resolve each `KeyProp`: base overridden by track interpolation at `timeMs` (no keys=base; endpoints outside range; lerp with ease linear=`p`, easeIn=`p*p`, easeOut=`1-(1-p)^2`, easeInOut=`p<.5?2*p*p:1-((-2*p+2)^2)/2`; `fontSize` from `item.text.fontSize`). Visibility=`override.visible ?? !item.hidden`; skip false. Inline: `position:absolute;left:x;top:y;width;height;box-sizing:border-box;transform-origin:center;opacity=resolved*override.opacity*animOpacity;transform:translate(animDx,0) rotate(rotationdeg) scale(scaleX*animScale,scaleY*animScale);pointer-events:none;display:block`. Anim progress `p=clamp((nowMs-start)/duration,0,1)`: pulse `scale=1+0.08*sin(pi*p)`; pop `scale=0.6+0.4*(1-(1-p)^2)`; slideIn `dx=40*(1-p)` + fade; fadeIn opacity `p`; shake `dx=10*sin(4πp)*(1-p)`. Text `.sf-item-text`: `textContent`=override/content, `white-space:pre-wrap`, font props, alignment, `-webkit-text-stroke` when strokeWidth>0, `text-shadow`. Shape `.sf-item-shape`: background fill, border if strokeWidth>0, radius, `clip-path` for ellipse/diamond/star/triangle. Image root `img.sf-item.sf-item-image`: `object-fit`, source from `assetId` else `image.src`; missing/unsafe → root with `.sf-item-missing` transparent class, no network.

OBS export (`files.js`): single self-contained HTML with inline CSS (`html,body{margin:0;width:100%;height:100%;background:transparent;overflow:hidden}`, 1920×1080 stage with top-left transform-origin, JS fit/center on resize), `@font-face` rules for project fonts, and CSP `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src data:; font-src data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'">`. Inline script contains `var __SF_RT__ = { createState: <fn.toString()>, trigger: ..., advance: ..., renderScene: ... };` plus project as a JS string literal with `<` escaped `\u003c` (no raw `</script>`). Bootstrap: `#sf-obs-stage`, `rt=createState(project,0)`, `start=performance.now()`, rAF loop computes time (loop modulo duration; else freeze at duration), calls `advance(project,t,now,rt)` + `renderScene(stage,project,t,now,rt)`, rescales stage to fit. `message` events with `data.sfTrigger={type,payload}` call `trigger(project,type,payload,currentTime,performance.now(),rt)`. Expose `window.__SF_OBS__ = { project, trigger(type,payload), now() }`. No editor code, test hooks, storage, or network.

## 8. Testing hooks and worker

- `SF.test` (built by `shell.js` after boot): `getProject()` clone, `getSelection()`, `getRuntimeState()` clone, `setTime(ms)`, `trigger(type,payload={})`→`events.simulate`, `triggerEvent(id,payload={})`, `snapshot()`→`{time,items:[{id,text,x,y,w,h,opacity,display,transform}]}` from `#sf-scene [data-sf-item-id]` using `textContent`, `offsetLeft/Top/Width/Height`, inline `style.opacity|display|transform`; `exportOBS()`→`files.buildOBS()`; `reset()` clears three storage keys, applies default without history, resets time/runtime/selection, flushes.
- Stable selectors: `#sf-scene [data-sf-item-id]`, `.sf-layer-row[data-item-id]`, `[data-layer-action]`, `.sf-key[data-key-id]`, `.sf-track[data-item-id][data-property]`, `.sf-event-row[data-event-id]`, `[data-sf-sim]`, `.sf-template-card[data-template-id]`, `.sf-asset-row[data-asset-id]`, `.sf-handle[data-dir]`, `[data-prop]` controls in `#sf-inspector`.
- External QA CLI checks live beside the app and never edit app files: `runtime-check.mjs`, `edit-check.mjs`, `files-check.mjs`, `obs-check.mjs` and `visual-check.mjs` drive the editor or exported OBS overlay in one headless browser via `SF.ready`/`SF.test` with no deps/network (boot/storage/default/presets, CRUD/history/autosave, drag/resize/snap/zoom, layers lock/hide/order, inspector, timeline scrub/play/keyframes, events simulate/conditions/actions, assets validation, JSON round-trip/invalid-import atomicity, OBS export rendering/trigger, accessibility/visual checks); `package.mjs` builds a self-contained HTML. Clean up via `SF.test.reset()`; never require network/server. The app ships no in-page test report or dynamic test loader.

## 9. Integration rules

- Work only in your file; no dependencies, generators, network at runtime/test, or screenshot assets. Make it visually excellent, dark-first, mobile-first at 320px, with premium typography, layered surfaces, crisp icon buttons, and original illustrated presets.
- Do not add global CSS, IDs, storage keys, schema fields, or runtime signatures without lead approval; extra private helpers are fine. Report: file paths, exported APIs implemented, contract ambiguities, and anything unverified.
