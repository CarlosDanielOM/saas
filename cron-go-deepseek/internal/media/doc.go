// Package media is the shared native-Go media operation layer for the
// media-optimize and vod-clip-recommender cron jobs.
//
// It ports dimabot/src/media_optimize/{probe,encode,ffmpeg,recipe,geometry,
// classify,media_headers,moov,webm,host,child_env}.ts and the process/media
// operations from dimabot/src/utils/ai/clip_recommendations/
// vod_clip_recommendation_runner.ts. Job database access, S3, Helix,
// OpenRouter, notifications, billing and every other network call stay in
// the job packages.
//
// Entry points:
//
//   - Command(ctx, name, args...) runs an executable without a shell, with
//     bounded stdout/stderr tails, kill-on-cancel process groups and no
//     terminal input. ProbeMediaFile/ProbeWorkerFile and RunFFmpeg apply the
//     same safety with the exact ffprobe/ffmpeg recipes used by TypeScript.
//   - ProbeMediaFile/ProbeWorkerFile return *Probe with the same fields and
//     MediaProbeError codes as probe.ts. ProbeWorkerFile and RunFFmpeg add
//     DIMA_MEDIA_OPTIMIZE_CHILD=1 for orphan cleanup.
//   - EncodeVariant, VerifyVideoMetrics, ClassifyMedia, EncodeArgs,
//     TargetSize, ReadMediaHeaders, MoovAtEnd and WebMCuesAtFront cover the
//     media-optimize worker's classification and verification logic.
//   - DownloadVod, MediaDuration, ExtractAudioSegment, RenderReviewWindow and
//     CutVideoSegment are the bounded yt-dlp/ffprobe/ffmpeg operations used
//     by the VOD clip workflow. Callers own URL validation and the rest of
//     the workflow; these functions never use a shell and pass arguments
//     directly to exec. TempWorkDir creates and removes an isolated 0700
//     work directory.
//   - ReadHostPressure, CanStartEncode, ShouldStopEncode,
//     StopOrphanMediaProcesses and PrepareWorkDirectory mirror host.ts.
//
// All I/O functions accept a context.Context. Timeout fields (ProbeOptions,
// FFmpegOptions and the VOD operation timeout arguments) bound the child
// process; parent cancellation kills the child process group and waits for
// exit. Text errors bound stderr tails by bytes and trim to a UTF-8 rune
// boundary; strings are native Go UTF-8 and never UTF-16.
package media
