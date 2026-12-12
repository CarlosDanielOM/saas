# Trigger media optimization (copies for OBS)

Status: planned 2026-12-04, revision 4 (after the GPT-6.2 Sol and Gemini 4 Neon plan reviews and the first code review). Scope: trigger media only (`MediaAsset` in S3: Triggers library, trigger looks, DimaFX items). The Overlay Studio Asset Library (GridFS) is out of scope for v1.

## Why

A 29 MB trigger video (1080×1080, 30 fps, 11.6 Mbps, MP4 index at the end) lagged in OBS even after it was cached. Caching saves the download, not the decoding: OBS's browser source still decodes every frame. Uploads at 11–22 Mbps, 1440p or 60 fps cost far more to decode than an overlay needs, and an index (`moov`) at the end adds round trips before the first frame when the file is not cached.

## Owner rules

- The original upload is always kept untouched. It is the last fallback.
- **Within limits** = shorter display side ≤ 1080 px, longer display side ≤ 1920 px (after rotation and SAR), ≤ 30 fps (by `avg_frame_rate`, threshold 30.5; `r_frame_rate` only when the average is `0/0` and it is ≤ 120, because iPhone VFR clips report `r_frame_rate = 600/1`), overall bitrate ≤ 6 Mbps.
- Copies are quality-based (CRF) with a bitrate cap, scaled to fit the limits (never upscaled), ≤ 30 fps, index at the front.
- Copies never count toward the storage quota (quota is `UserMediaLibraryItem.quotaBytesCharged`; copies add no library items).
- Existing media is backfilled by the same worker.
- iPhone MOV videos are accepted after the streamer confirms a warning (may still not work correctly). HEIC/HEIF photos stay refused.
- Green-screen keying is a later feature (chromakey + despill → VP9 with alpha).

## What gets made

"Compatible H.264 original" = H.264 8-bit `yuv420p` (baseline/main/high), SDR, audio AAC LC ≤ 2 channels or none, in MP4/MOV. Any 10-bit, 4:2:2/4:4:4 or HDR source within limits is re-encoded (`h264` encode, plus `hevc` encode for HEVC sources), never skipped or remuxed.

| Upload | Copies |
|---|---|
| Compatible H.264 original, within limits, MP4, index at front | none |
| Compatible H.264 original, within limits, index at end or MOV | `h264` remux (stream copy, `+faststart`, display matrix kept) |
| H.264 not compatible (10-bit, 4:2:2, DTS/other audio, MKV/AVI…), within limits | `h264` encode |
| HEVC, within limits | `hevc` remux if index at end or not MP4 · `h264` encode |
| VP8/VP9 WebM, within limits | none |
| AV1 or other codec, within limits | `h264` encode |
| Over limits (any limit), no alpha | `vp9` + `hevc` + `h264` encodes, each independent: one failing does not discard the others |
| Has alpha, over limits | `vp9` with alpha only (H.264/HEVC would turn transparency black) |
| Has alpha, within limits, VP8/VP9 WebM | none |
| Has alpha, any other codec (ProRes 4444, QuickTime Animation…) | `vp9` with alpha |
| GIF / PNG / APNG / JPEG / BMP / TIFF / still WebP | `webp` (quality 80, alpha kept, animated stays animated with the same frame count and timing, shrunk to fit 1920×1080). Discarded if not smaller, or if animation would be lost. |
| Animated WebP (RIFF `VP8X` with the animation flag / `ANIM` chunk) | none (`skipped`; ffmpeg can't decode it, and it is already WebP) |
| SVG | none (`skipped`) |
| Audio | none (`optimize.status = 'skipped'`) |

### Encode recipe (version 1)

- Streams: `-map 0:V:0` (first real video stream, never cover art) and `-map 0:a:0?` (first audio, optional). Subtitles/data dropped.
- Audio for MP4 outputs: copy if AAC, else AAC 160k; none if absent. WebM: Opus 128k.
- `h264`: `libx264 -preset slow -crf 20 -maxrate 5600k -bufsize 11200k -profile:v high -pix_fmt yuv420p`, MP4 `-movflags +faststart` (5.6 Mbps leaves room for audio inside 6 Mbps).
- `hevc`: `libx265 -preset medium -crf 24 -x265-params vbv-maxrate=3800:vbv-bufsize=7600:pools=6:frame-threads=2 -tag:v hvc1 -pix_fmt yuv420p`, MP4 `+faststart`.
- `vp9`: `libvpx-vp9 -deadline good -cpu-used 4 -row-mt 1 -crf 32 -b:v 3600k`, WebM with `-cues_to_front 1`.
- Alpha is detected from `tags.alpha_mode == 1` **or** an alpha `pix_fmt` (`yuva*`, `rgba`, `argb`, `bgra`, `ya*`, `gbrap*`). Alpha VP8/VP9: decode with `-c:v libvpx` (VP8) or `-c:v libvpx-vp9` (VP9) before `-i` (ffmpeg's native decoders drop alpha); output `-pix_fmt yuva420p -auto-alt-ref 0`. The worker checks the output still has a non-empty alpha plane; otherwise the copy is discarded.
- `webp`: `libwebp_anim` (animated: GIF, APNG with `frames > 1`) or `libwebp` (still) `-quality 80 -loop 0`.
- Every MP4 output: `-sn -dn` (drops subtitles and QuickTime `tmcd`/`mebx` tracks); HEVC remux adds `-tag:v hvc1`; audio copied only when AAC LC ≤ 2 ch, else `-c:a aac -b:a 160k -ac 2`; WebM audio `-c:a libopus -b:a 128k -ac 2`.
- Geometry: display size is computed in TypeScript from coded size, SAR and the display-matrix rotation (`side_data_list[].rotation`; `tags.rotate` as fallback). Transcodes auto-rotate. The target `(outW, outH)` is computed in TypeScript: keep aspect, clamp long ≤ 1920 and short ≤ 1080 (so 1440×1440 → 1080×1080, 1600×1200 → 1440×1080), never upscale, always round down to even (also for within-limits encodes such as 853×480 → 852×480); passed as `scale=<outW>:<outH>,setsar=1`.
- Frame rate: over the limit → `fps=25` for ~50 fps sources (49–51), else `fps=30`, with `-fps_mode cfr` (timestamp-aware dropping keeps A/V sync). Within-limits VFR sources keep their timing.
- HDR (`color_transfer` smpte2084 or arib-std-b67): `zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=tv,format=yuv420p`; input defaults `zscale=pin=bt2020:tin=<transfer>:min=bt2020nc` when primaries/matrix are `unknown`; outputs tagged `-color_primaries bt709 -color_trc bt709 -colorspace bt709` with HDR/Dolby Vision side data dropped. Missing colour metadata on non-HDR sources = treated as SDR BT.709.
- **Untrusted input safety** (every `ffprobe`/`ffmpeg` call, API and worker, including the existing thumbnail generator): `-protocol_whitelist file,pipe`, `-enable_drefs 0` for MOV/MP4, `execFile`/`spawn` without a shell, random temp file names, and an allowlist of probed `format_name`s (`mov,mp4,m4a,3gp,3g2,mj2`, `matroska,webm`, `avi`, `flv`, `asf`, `gif`, `apng`, `png_pipe`, `jpeg_pipe`, `bmp_pipe`, `tiff_pipe`, `webp_pipe`, `image2`); anything else (`hls`, `concat`, `tty`, `bin`, …) → `skipped`/`unsupported` and never decoded.
- Each finished output is probed before publication (codec, dimensions ≤ box, fps ≤ 30, index at front, duration within 2 % of the source, bitrate ≤ cap + 10 %). A failing output is discarded.

Measured on the 20 s Moon clip with 6 threads: H.264 slow 16 s → 11.8 MB; HEVC medium 17 s → 6.9 MB; VP9 24 s → 4.2–5.3 MB; WebP (3.8 MB GIF) 1 s → 0.8 MB.

## Data model (`MediaAsset`, additive)

```ts
probe?: { container: string; vcodec?: string; vprofile?: string; pixFmt?: string; acodec?: string;
          width?: number; height?: number;          // display size, after rotation and SAR
          fps?: number; bitrateKbps?: number; durationSec?: number; moovAtEnd?: boolean;
          alpha?: boolean; hdr?: boolean; frames?: number; animated?: boolean; probedAt: Date };
optimize?: { status: 'pending' | 'running' | 'done' | 'failed' | 'skipped'; version: number;
             reasons: string[];  // 'resolution' | 'fps' | 'bitrate' | 'codec' | 'container' | 'index' | 'image' | 'too_large' | 'unsupported' | 'audio'
             attempts: number; nextAttemptAt?: Date | null;
             claim?: string | null; leaseUntil?: Date | null;   // random token per claim
             pendingKeys: string[];                              // keys this claim may have uploaded, for crash cleanup
             failedKinds: string[]; lastError?: string | null; updatedAt: Date };
variants?: Array<{ kind: 'h264' | 'hevc' | 'vp9' | 'webp'; remux: boolean; s3Key: string; mimeType: string;
                   bytes: number; width?: number; height?: number; alpha?: boolean; version: number; createdAt: Date }>;
```

- Index `{ 'optimize.status': 1, 'optimize.nextAttemptAt': 1, createdAt: -1 }` for the claim query. The thumbnail generator creates thumbnails with `optimize.status: 'skipped'` so they never enter the queue.
- `moovAtEnd` is not an ffprobe field: it comes from a small Node reader of top-level ISO BMFF boxes (`size == 1` 64-bit and `size == 0` to-EOF handled), bounded to 64 boxes.
- `optimize` missing = not looked at yet (backfill). Upload runs a bounded ffprobe (10 s, `maxBuffer` 2 MiB, at most 2 at once in the API process) on the temp file and sets `probe` + `optimize.status = 'pending'` (or `'skipped'`). A probe timeout leaves `pending` without `probe`; the worker probes again.
- **Variant keys are unguessable and unique per attempt**: `<directory of the stored original s3Key>/opt/<16 random hex>-<kind>.<ext>` (an original key without a directory uses `opt/…` at the bucket root, never `./opt`). Copies are always found and deleted through the stored `variants[].s3Key` / `pendingKeys`, never by rebuilding a key. Public-read, `Cache-Control: public, max-age=31536000, immutable`. A promotion that changes scope does not move existing copies.
- Public marketplace / library responses (`GET /triggers/assets/public` currently spreads the whole row) are explicitly projected and never include `probe`, `optimize` internals, error text or variant keys. Streamer-facing library responses get only the summary below.
- Video thumbnails (`scope: 'system'`, `library/thumbnails/…`) are never optimized.

## Worker `media-optimize` (cron)

- Load gate first (below), **before** claiming, so a lease is never held while waiting.
- Registered in `WORKERS` with `enabledEnv: 'MEDIA_OPTIMIZE_ENABLED'` (pause switch). `MEDIA_OPTIMIZE_BACKFILL_LIMIT` caps how many not-yet-looked-at (backfill) assets it takes in total; release starts at 5 (canary), then unset.
- **Claim**: `findOneAndUpdate` one asset (`deletedAt: null`, not `system`, `optimize` missing or `pending` with `nextAttemptAt` due, or `running` with an expired lease) → `status: 'running'`, new random `claim`, `leaseUntil = now + 60 s`, `attempts + 1`. Heartbeat every 20 s conditional on `claim`; a failed heartbeat cancels the job. Fresh uploads first; when both exist, every other claim goes to backfill so neither starves. Newest first.
- **Before upload**, the claim adds the key it is about to write to `pendingKeys` (conditional on `claim`). **Publish** = one update conditional on `_id`, `claim`, `deletedAt: null` and the original `s3Key`, which sets `variants`, `status: 'done'`, clears `claim` and `pendingKeys`. If that update matches nothing, the worker deletes only its own keys (unique per attempt, so never another claim's copy).
- A later claim first deletes any leftover `pendingKeys` from a crashed claim.
- **Retries**: up to 3 attempts, 10 min then 1 h apart, then `failed`. A `running` row whose lease expired with `attempts >= 3` (the worker crashed three times on it) becomes `failed` instead of being claimed again. Host-pressure cancels don't count as attempts. Raising `version` does not re-queue old assets automatically; that's a separate, explicit script.
- **Ineligible** rows get a terminal status immediately (audio → `skipped`/`audio`; unsupported → `skipped`/`unsupported`), so they are never rescanned.
- **Input**: downloaded through the S3 client by `s3Key` (never a stored URL) to a temp dir inside the container (not the host tmpfs), byte cap 210 MB. Probe with a 20 s timeout and `-protocol_whitelist file`. Limits before decoding: video over 3840×2160 or 600 s, image over 8192×8192 or 1,000 frames → `skipped`/`too_large`.
- Between variants of one job the load gate is checked again; under pressure the job deletes its unpublished outputs, releases its lease back to `pending` (no attempt counted), and the next claim starts over (a job publishes once, at the end).
- **Process control** (the cron container has no CPU/memory limit, so the worker caps itself):
  - ffmpeg runs under `nice -n 10` with decoder `-threads 4`, `-filter_threads 2`, encoder threads 6 (x265 `pools=6`), `-nostdin`, stderr kept to the last 64 KB, and a marker (`-metadata comment=dima-media-optimize`).
  - Timeout per encode: min(20 min, max(120 s, 8 × duration)); output size cap 500 MB (checked while encoding).
  - Killed (SIGKILL to the child) on timeout, lost lease, worker shutdown (SIGTERM/SIGINT handlers), and sustained host pressure (checked every 5 s during a job: load1 > 16 or MemAvailable < 4 GB for 15 s → kill, requeue without counting an attempt).
  - The worker uses `runWorker`'s `stopping` signal for shutdown and sets no short `watchdogMs`; every S3 call and encode has its own timeout. On shutdown the lease is released back to `pending` without counting an attempt, so deploys don't burn retries.
  - Animated image encodes: skip over 1,000 frames or 400 megapixels of total decoded frames.
  - On worker start, any process whose command line carries the marker is killed (covers a watchdog exit that left an encoder behind), and the temp dir is emptied.
- **Load gate** before each job: wait while load1 > 8 or MemAvailable < 8 GB (`/proc/loadavg`, `/proc/meminfo`, host values).
- Pacing: idle poll 10 s; no sleep while ready work remains (load gate and retry times excepted).

## Choosing a copy

### `GET /media/:id/sources?k=…` (new, JSON)

Same signature and scope checks as `GET /media/:id`. `Cache-Control: private, no-store`. Returns

```json
{ "data": { "alpha": false, "sources": [ { "kind": "vp9", "url": "https://…/opt/….webm", "mimeType": "video/webm" }, …, { "kind": "original", "url": "https://…" } ] } }
```

- Order: `vp9`, `hevc`, `h264` (encode or remux), then `original` last; images: `webp`, `original`. Only ready variants are listed. The original is always listed once, last.
- URLs are the direct storage URLs (immutable, cacheable a year), so repeat plays don't hit the API.

### `GET /media/:id` (unchanged contract for every existing caller)

- No new parameters. Videos redirect to the `h264` copy when one exists, images to `webp`, else the original. Never VP9/HEVC, so old OBS pages, the DimaFX dashboard, the Twitch panel and website previews keep working with no player change.
- `v=orig` is not needed; the original is always reachable through `/sources`.
- Stays `Cache-Control: private, no-store` (including errors), so deleting or rolling back a copy takes effect at once.

### Players (OBS + Studio)

- **Capabilities**, checked once per page with a 300 ms budget (absent, rejected or slow = no hardware codecs): `navigator.mediaCapabilities.decodingInfo({ type: 'file', video: { contentType, width: 1920, height: 1080, bitrate: 4e6, framerate: 30 } })` for VP9 `video/webm; codecs="vp09.00.40.08"` and HEVC `video/mp4; codecs="hvc1.1.6.L120.90"`. A codec counts when `supported && powerEfficient`. This is a preference only; the step-down protects playback.
- **Rewrite rule**: only URLs whose origin is the configured API origin and whose path is exactly `/media/<24 hex>` (parsed with `URL`; the `/sources` URL keeps `k`, other parameters and any `#t=` fragment). Audio is never rewritten. Anything else plays as today.
- The capability check is a cached promise started at page load; a play request awaits it (bounded by its 300 ms budget) before choosing a source.
- **Playback**: fetch `/sources` with `no-store` (1.5 s timeout; on failure use the plain URL as the only source). Candidates = sources filtered to the hardware codecs (`vp9`/`hevc` dropped when not hardware-decoded, except an alpha asset keeps `vp9`), each distinct URL tried **once**, in order. On the Studio OBS page, a visible matching trigger layer can ask for a plain trigger file’s sources alongside event details; its players use that event’s answer only if the details confirm the same URL and it is at most 1.5 s old. Otherwise they look up sources themselves. This is not a cache: audio and trigger looks are excluded, event end or mismatch aborts and drops the lookup, and at most 64 are held.
- **One playback = one attempt state**: before a copy starts, an error or missed deadline advances to the next; only the last failure reports failure / ack (DimaFX). The helper reuses its element; Studio stops and remounts it. After a copy starts, Studio can also step down on an error, while a helper reports that error as final. Both can replace a stuck download at its current position under the conditions below. Teardown cancels pending attempts; a played copy is never restarted from zero.
- Studio specifics: in `overlay-media.component.ts` a `play()` rejection with `NotSupportedError` goes to the same idempotent per-attempt error handler as the element's `error` event (one failure advances one step, never two); `NotAllowedError` keeps today's tap-to-play. In `overlay-layer.component.ts` the host carries `data-overlay-retrying` while candidates remain, and `waitForOverlayMedia` treats it as neither ready nor failed; `failedSource`/`failed` only after the last candidate; a step-down remounts the media element so `timedVideo` never reuses a failed element.
- Players: `dimabot/src/server/routes/public/trigger.html`, `dimabot/src/server/routes/public/dimafx-player.js` (shared vanilla helper served by the API), dimasite `overlay-media.component.ts`, `overlay-layer.component.ts` (look image/video), readiness in `overlay-image-readiness.ts` / `overlay-runtime.component.ts`. Studio previews use the same components, so they match OBS.
- `overlays/test-playback.ts` resolves media through `resolveTriggerPlaybackAsset` (library item first, legacy fallback kept) instead of the raw `storageUrl`.

### Copy reports

Each OBS page tells the API how every showing of a trigger file went, so the owner can see which copy OBS played and whether lag comes from us (file, copy, download) or the streamer's PC. One report per showing, sent when it ends (played out, removed or skipped, failed for good), and best effort when the page closes (`pagehide`; the trigger page and the Studio OBS runtime flush before they drop their socket). Pages: the trigger page and the DimaFX overlay (`play()` → `onEnd` in `media-sources.js`, payload from `copyReport`), and the Overlay Studio OBS runtime only (`MediaCopyReports`, provided by `overlay-runtime.component.ts`; the editor, its previews and the website never report). Only trigger media links (`/media/<24 hex>`, not audio) are reported. In Studio, a look layer's showing begins when the layer mounts (hidden alerts included: their lookup, step-downs and failures count) and is keyed on the event id; job media (`app-overlay-media`) is measured from its mount, which is its play request.

- Event `media-played` on the page's own socket (`/overlays/triggers/:channel`, `/overlays/dimafx/:channel`, `/overlay-studio/:publicId`). Payload: `{ assetId, kind, playId, failed, hw, stepDowns, loadMs, startMs, stalls, stallMs, dropped, frames, durationMs, triggerID? | eventId? }`. No URL, ever: the asset id comes from the link's path, `kind` from the `/sources` entry that played. The trigger page's failure logs name only the asset id and type (the link can carry a signed `k`).
- What the numbers mean:
  - `kind`: the copy that played last (`vp9`, `hevc`, `h264`, `webp`, `original`); null when none started, or when the page could not name it (no `/sources` answer: the plain link, which redirects to a copy).
  - `loadMs`: from the showing's start (the `play()` call on the OBS helper pages; the layer's mount in Studio) to the first frame (`loadeddata`) or the picture's `load`, the `/sources` lookup included. Long = download or network.
  - `startMs`: from the play request (an alert's reveal; a timed look video's scheduled play; the `play()` call on the helper pages) to the first `playing` (`load` for pictures). A copy already loaded or playing by the reveal counts as 0. Null when nothing started, or the showing was never asked to play (removed while hidden). Long = download or network (the file, its copy, the CDN, the streamer's connection).
  - `stalls` / `stallMs`: one stall per run of `waiting` after that copy has played, while visible and outside a seek; time runs until `playing`, pause, end, `emptied`, seek, page hide or copy replacement. Startup waits, seeking and hidden time are excluded. Stalls can reflect download, network or decoding; they do not prove the cause.
  - `dropped` / `frames`: `getVideoPlaybackQuality()` of each copy that played, read before its element is reset and summed (a copy that fails mid-play and its replacement both count); null for pictures or when unsupported. Many dropped frames = the streamer's PC or OBS can't decode or render in time (CPU/GPU load, encoder settings), not the download.
  - `hw`: what `navigator.mediaCapabilities.decodingInfo` says for the played copy's format at 1080p30 (`supported && powerEfficient`): the browser's estimate for that format, not a measurement of this file. False = no hardware decode for that format on that PC; null = not checked (WebP, the original, no API, over 300 ms). Transparent VP9 reports false because Chromium decodes its alpha in software. The pages ask VP9, HEVC and H.264 once at load (the same checks choose VP9/HEVC copies), so most reports carry it at once. When a playing copy fails and another takes over, `kind` and `hw` are the replacement's.
  - `stepDowns`: copies given up before start or after a stuck download; Studio also switches after a playing copy errors, while helper pages fail on that error. `failed`: playback failed for good (including a helper error after playback started). `durationMs`: wall clock from the start (or the reveal, if later) to the end.
- Server (`src/media_optimize/copy_reports.ts`): the channel is the socket's own (namespace or authenticated overlay), never the payload's. `assetId` must be 24 lower-case hex, `kind` one of the five or null, `failed` strictly boolean, `hw` boolean or null, ids short strings without `/` or `?`; numbers must be finite and ≥ 0, are rounded and clamped (`stepDowns` ≤ 10, `loadMs` and `startMs` ≤ 120 000, `stalls` ≤ 1000, `stallMs` and `durationMs` ≤ 1 h, `dropped`/`frames` ≤ 10⁶, `dropped` ≤ `frames`). Anything else is ignored silently.
  - Delivery ledger: the trigger page namespace has no token, so a trigger-page report counts only when the API really sent that file there. `POST /triggers/:channelID/send` (the bot's `$(trigger.send)` goes through it too) records, per channel, asset id and trigger id, one allowance for each socket that received it (by socket id, at most 50 sockets, at most 10 owed per socket), for 15 minutes; a report uses its own socket's allowance only, so another socket on the namespace can never use up the real page's. No socket connected (a Studio-only channel) grants nothing. DimaFX deliveries are bound the same way: a redelivery grants only sockets the item reaches for the first time (a page that reloads mid-item has a new socket and gets its own). Studio reports come from the overlay's own namespace and need none. In memory, at most 100 entries per channel page and 5000 in all (the channel granted to longest ago gives way first), expired entries pruned on the next grant. An API restart forgets them: only showings in flight lose their report.
  - Caps (checked together; a refused report takes no slot or allowance): 30 per socket, 120 per channel page (20 for the trigger page) and 600 for the whole process, per minute. At most 1000 channel windows, least recently used first (no scan).
  - Name lookup: the asset (not deleted) and the channel's active library item, cached 10 minutes; concurrent lookups of one file share a query; unusable assets are remembered for a minute apart from the names. No row when the lookup fails (fails closed), or for an unknown, deleted, `system` or audio asset, or another channel's private file. The trigger page also needs the file to be the channel's own or in its active library (a public marketplace file alone doesn't count). The name is the library alias or the display name.
- Row: activity `system` / `media_copy`, `ref` = asset id, `durationMs`, data `kind, page, file, triggerID|eventId, stepDowns, loadMs, startMs, stalls, stallMs, dropped, frames, hw` (12 keys, the limit). Outcome `failed` (`no_start` when no copy started, `media_error` when it failed while playing), `skipped` (`not_started`: removed before any copy started), else `ok`. The activity log has no warning outcome (adding one would change the `problems_at` partial index), so a laggy play stays `ok` and the admin line marks it as a warning: a stall, `startMs` over 3000, or more than 5 % frames dropped.
- Admin (channel Activity tab and the feed): "Moon_meme · WebM copy" / "loaded in 1.2 s · started in 0.4 s · 2 stalls (1.3 s) · 3% frames dropped · no hardware decode (browser check) · switched copy once · Overlay Studio", zero parts left out (a file that never started: "tried 3 copies"), a stall under 50 ms as "<0.1 s" (`admin/src/app/shared/feed/feed-format.ts`).
- Known limits (Sol and Neon reviews, round 2; set aside 2026-12-04): the rows are a diagnostic, not proof. Anyone who knows a channel id can join its trigger page namespace and send one made-up report per file the API sends while connected (its own socket's allowance); a holder of a published overlay link can send Studio reports for events never delivered (any of the channel's own or public files). Both stay inside the caps and only the owner sees the rows; a token for the trigger page and a Studio delivery receipt would close it. A page that is disconnected at the moment of a send (and gets it replayed on reconnect), a DimaFX page that reconnects mid-clip (new socket id) and a showing that ends while the page is offline lose that one report (Sol round 3). In Studio, a video waiting for a click (autoplay refused; OBS never refuses) that the runtime then expires is reported as skipped, not failed; a mid-play error that causes a switch is not itself a stall; a stuck-download switch records both the observed stall and the switch.
- Check: `ops/checks/copy-reports-api.mjs` (overlay API suite) drives the real candidate over the trigger page and Studio sockets.
- Compatibility: pages from before this release send nothing (or no `loadMs`, read as unknown); an API without the handler ignores the event. No protocol bump. Release order api → site → admin.

## API surface for the website

- Streamer library responses (`mapLibraryItemResponse`) add `asset.optimize = { status, reasons, originalBytes, optimizedBytes? }`; `optimizedBytes` is the `h264` copy (video), the `vp9` copy (alpha video) or the `webp` copy (image), only when it exists and is smaller than the original. No `lastError` or stderr is ever returned.
- The upload response includes the same, from the upload-time probe.
- Upload allowlist adds `video/quicktime` and `video/mov` (`.mov`); `trigger.route.upload-mime.test.ts` changes accordingly. Files with an empty or generic MIME (`application/octet-stream`) are identified by extension + bounded ffprobe and accepted only if they are an allowed type. HEIC/HEIF stay refused.

## Website

- Upload surfaces: the Triggers page, the look media picker **and the Media Library page** (`features/library/media-library-page.component.ts`, which today skips `getTriggerUploadIssue`). `getTriggerUploadIssue` splits into `'heic'` (refused), `'mov'` (needs confirmation) and `'unsupported'`; a `.mov` file with an empty `file.type` counts as video.
- Before upload: read the video's metadata in the browser (3 s timeout; an error or timeout means "unknown" and never blocks the upload; the object URL is revoked). If bigger than 1920×1080 by orientation, or size × 8 / duration > 6 Mbps, show: "This video is higher than OBS can play reliably. We'll make a 1080p/30 copy." Frame rate can't be read in the browser; the server's reasons cover it after upload.
- MOV (by extension or `video/quicktime`): its own warning, shown even if the browser can't read the file: iPhone videos can't play in OBS as is, will be converted, and may still not work correctly; "Upload anyway" / "Cancel". Both upload flows.
- Library items (Triggers page library and Media Library page): a small badge, "Optimizing for OBS…" (pending/running), "Optimized · saved 17 MB" (done with savings; nothing when the saving is under 1 MB); nothing for skipped or failed. Pending items visible on the page refresh every 15 s until terminal, stopping on channel change or leaving the page.
- English and Mexican Spanish.

## Delete

- Library delete refuses when the asset is still used by a trigger, a look **or any DimaFX item of the channel that isn't deleted** (even a disabled one: it can be re-enabled). DimaFX item creation takes the same media lock as library delete.
- Deleting an asset (library delete, `cleanupChannelMediaOwnership`) **tombstones** the row in one atomic `findOneAndUpdate`: `deletedAt`, `deletion = { requestedAt, keys: [original, variants, pendingKeys, thumbnail key] }`, and the optimize claim cleared (so a running job can't track, upload or publish). The tombstone is written **before** the library item is hidden; a retried delete that finds the asset already tombstoned succeeds and only finishes the library removal. The keys are deleted right away; the thumbnail row is tombstoned the same way (best effort: the sweeper also covers it). Every read that serves, lists or references assets filters `deletedAt: null`.
- **Sweeper** (media-optimize worker, at most every 5 min, load gate open): rows whose `deletion.requestedAt` is over 10 min old get all their keys deleted again (this catches a copy whose upload landed after the delete; its key was in `pendingKeys` before the upload started), then the row is removed. It also deletes the parent's live `scope: 'system'` thumbnail row and key. Keys are collected defensively (malformed fields are ignored). A failure keeps the row and backs it off (`deletion.attempts`, `deletion.nextAttemptAt` = now + min(5 min × 2^attempts, 6 h); missing = due), so failing rows never starve the rest. Rows with `deletedAt` but no `deletion` are never touched.
- Thumbnails: not generated for inputs the probe refused or found too large; downloaded with a byte cap and probed before decoding, ffmpeg locked to the probed demuxer with thread and pixel caps; the output fits a 480×480 box without upscaling and is refused over 1 MB before it is read. Publication is conditional on the parent being live and still without a thumbnail; after an uncertain write the parent is re-read before anything is deleted.

## Checks

- Fixtures are generated with ffmpeg (no streamer files): 4K/60 high bitrate, 50 fps, VFR phone-style clip, rotated MOV with display matrix, 10-bit HDR HLG clip, anamorphic SAR, odd dimensions, H.264 with index at end, H.264 + DTS in MKV, silent video, cover-art MP4, HEVC within limits, VP8 alpha, VP9 alpha, animated GIF, still PNG with alpha, oversized image.
- Unit: classification, recipe arguments, `/sources` ordering, player candidate filtering and URL rewrite.
- Worker against a disposable S3-compatible store and a test Mongo: every fixture's expected copies and output probes; crash after upload (pending keys cleaned), stale claim cannot publish or delete the winner's copy, delete during encode + immediate re-upload of the same file name, host-pressure cancel, timeout kill, worker restart kills a leftover marked ffmpeg.
- Browser (Playwright Chromium: plays VP9 and WebP; no licensed H.264/HEVC decode): candidate order and single-attempt step-down on forced errors, DimaFX ack only after the last candidate, readiness timing, alpha VP9 composited.
- Not verifiable here: real OBS decoding with hardware acceleration on/off, and `powerEfficient` truthfulness in CEF. The owner tests in their own OBS after release.

## Implementation notes (from the build)

- Upload: an empty or `application/octet-stream` MIME is accepted only for video/image extensions, stored with that extension's MIME, and only if the probe confirms it (otherwise 400 — the one case where a probe can fail an upload). Audio is `skipped/audio` and SVG `skipped/unsupported` at upload. A probe that can't start within 10 s counts as a timeout. Uploads write `optimize` without `nextAttemptAt`; the worker treats missing/null as due.
- Backfill cap: `MEDIA_OPTIMIZE_BACKFILL_LIMIT` is enforced with a durable counter (`media_optimize_worker_state`), so it survives restarts; an interrupted claim still uses up a canary slot.
- API player helper: `dimabot/src/server/routes/public/media-sources.js`, served at `/overlays/media-sources.js` (`dimafx.html` loads it before `dimafx-player.js`). API origins: `https://api.domdimabot.com` and the origin that served the script.
- Players (OBS `media-sources.js` and Studio `overlays/media-sources.ts` use the same numbers, from `dimabot/src/media_optimize/player_budget.ts`): `START_BUDGET_MS` 8000 counted from the player’s `/sources` resolution (an early Studio lookup can already be in flight); each copy before the original gets one hard start deadline `min(3500, (5500 − elapsed) / copies left including it)`, set once and never moved by progress events; a copy whose deadline would be under 750 ms is skipped without loading; the original always gets `max(2500, 8000 − elapsed)` and its failure ends the initial attempt. Video/audio count as started on `playing`, images on `load` (`loadeddata` only for Studio alert layers held on frame 0). The DimaFX queue's startup allowance is `START_BUDGET_MS + 500`. Studio sets `data-overlay-retrying` during a lookup or step-down and while a failed candidate still has a fallback.
- **Stuck downloads after playback starts:** during a visible, non-seeking stall, 3.5 s without a `progress` event triggers a check; each `progress` resets that timer, even for a slow download. A non-alpha trigger video with another candidate steps down only if less than 0.5 s is buffered ahead (missing or unknown range counts as zero). The last candidate and transparent files are never abandoned for a stall. The replacement resumes at the stopped position; timed Studio layers instead follow their alert clock. Each replacement before the last gets 3.5 s to start; the last has no stall-recovery start deadline but can still fail on error. Studio does not switch while awaiting a gesture or scrubbing. This is separate from the initial start budget and does not guarantee recovery when bytes continue arriving or decoding is the bottleneck.
- Output validation: per-codec bitrate caps with a short-clip allowance (remux copies are held to the 6 Mbps source limit instead), opaque alpha planes don't require transparent output, duration tolerance max(2 %, 0.15 s), undefined output fps allowed for VFR sources without an fps filter; WebP may drop the alpha plane of a source with no transparent pixel.

## Release order

1. `api`: upload probe and MOV, `/sources`, delete protocol (variants, pending keys, thumbnails, DimaFX check), conditional thumbnail publication, players served by the API, Studio test resolution. Nothing produces copies yet, so `/sources` returns only the original.
2. `cron`: worker with `MEDIA_OPTIMIZE_BACKFILL_LIMIT=5`; inspect the five results (sizes, probes, playback), then lift the limit.
3. `site`: Studio players, upload warnings, badges.

## Release record (2026-12-04)

- `api`: api-dd390f88a2ad, checks `media-sources-api.mjs`, `media-signed-links-api.mjs`.
- `cron`: cron-ac83b3e338fb, checks `media-optimize-worker.mjs` (4/4) and `cron-typescript-workers.mjs` (13/13). The 5-asset canary converted cleanly (the 29 MB over-limit video: VP9 4.3 MB, HEVC 3.7 MB, H.264 7.6 MB at 1080×1080), and config run cron-ce8b69bc0b5b lifted the limit. Backfill: 121 streamer assets, 94 with copies and 27 skipped (13 audio, 14 videos already in spec), 0 failed. Videos total 324 MB as originals and 116 MB as their smallest copies. The 81 system thumbnails are excluded by design.
- `site`: site-785409b600dc. Passed: `trigger-media-types-browser`, `alert-timed-video-browser`, `demo-player`, `alert-keyframes-browser`, and the motion and renderer suites. The stacking, AST-readiness and image-readiness checks were run from copies with a scratch screenshot path, because root-owned `/tmp` leftovers break them. `trigger-look-editor-browser` failed twice with 4 extra Studio requests while a look was open, then passed 10 times in a row (cause unknown, not caught).
- Open pages pick the copy chooser up only after one source refresh. Until then the plain link already redirects them to the H.264/WebP copy.

Copy reports (2026-12-04, master ad11e2fc): `api` api-f4b5a21445f7 (overlay API suite 13/14, the known dima032 failure only; `copy-reports-api` included), `site` site-d4f5f577747d (`copy-reports-browser` 5/5 plus trigger-media-types, alert-timed-video, trigger-filters, runtime-quirks, picture-ready, keyframes, the renderer and motion suites, demo-player; the motion suite's known "raid range summary" timeout passed on rerun), `admin` admin-e5e4481ecaa3 (`admin-console-activity-browser` with copy-report rows). Reviews: Neon and Sol, three rounds each. Cloudflare kept the previous `/overlays/media-sources.js` cached (max-age about 20 h) at release: the old trigger page and DimaFX send reports only once that cache expires (or is purged); the Overlay Studio OBS page reports after one source refresh.

### Known gaps (set aside, not fixed)

- A thumbnail PUT can land before its row on a worker crash, leaving an orphan thumbnail object.
- DimaFX redelivery to a freshly reloaded OBS page.
- Library reference counts can race.
- No compound index for the sweeper backoff query.
- Reward edits to userInput/skipQueue can't be reverted. An edit to an existing reward is not reverted when the trigger update throws.
- Website players:
  - A short alert can end before a stuck copy steps down or a lone original is reported.
  - Untimed videos refused even muted (iOS Low Power) step through their copies to a media failure, with no click wait.
  - The click prompt reuses the "Enable sound" text.
  - In the editor, switching a video between timed and untimed (Loop toggle) can leave the replacement unwatched.
  - Switching a layer's file away and back (Undo) can keep a stale "played" record.
  - `alreadyStarted` (`!paused && readyState >= 3`) still counts as a start for untimed videos after scrubbing.
- The OBS trigger helper ends a trigger on a mid-playback error, while Studio steps down to the next copy.
