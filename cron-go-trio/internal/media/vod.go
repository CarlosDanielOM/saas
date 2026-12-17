package media

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/core"
)

const (
	vodMinTimeout      = 60 * time.Second
	vodCommandCapBytes = 4000
	clipClockFilter    = "drawtext=fontfile=" + ClipClockFontPath + ":fontsize=31:fontcolor=white:x=4:y=4:box=1:boxcolor=black@0.85:text='%{eif\\:t\\:d}s'"
)

func parseEnvTimeoutMs(vars core.Vars, key string, fallback, minDuration time.Duration) time.Duration {
	if vars == nil {
		return fallback
	}
	raw := strings.TrimSpace(vars.Get(key))
	if raw == "" {
		return fallback
	}
	ms, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(ms) || math.IsInf(ms, 0) || ms <= 0 {
		return fallback
	}
	d := time.Duration(ms) * time.Millisecond
	if d < minDuration {
		return minDuration
	}
	return d
}

// VODDownloadTimeout reads CLIP_RECOMMENDATION_DOWNLOAD_TIMEOUT_MS with a 60s
// floor and 3h default, matching vod_clip_recommendation_runner.ts.
func VODDownloadTimeout(vars core.Vars) time.Duration {
	return parseEnvTimeoutMs(vars, "CLIP_RECOMMENDATION_DOWNLOAD_TIMEOUT_MS", DefaultVODDownloadTimeout, vodMinTimeout)
}

// VODCommandTimeout reads CLIP_RECOMMENDATION_FFMPEG_TIMEOUT_MS with a 60s
// floor and 30m default, matching vod_clip_recommendation_runner.ts.
func VODCommandTimeout(vars core.Vars) time.Duration {
	return parseEnvTimeoutMs(vars, "CLIP_RECOMMENDATION_FFMPEG_TIMEOUT_MS", DefaultVODCommandTimeout, vodMinTimeout)
}

func formatSecondsArg(sec float64) string {
	return strconv.FormatFloat(sec, 'f', -1, 64)
}

// VODDownloadArgs builds the yt-dlp argument list for downloading a Twitch VOD.
func VODDownloadArgs(vodURL, outputPath string) ([]string, error) {
	url := strings.TrimSpace(vodURL)
	out := strings.TrimSpace(outputPath)
	if url == "" || out == "" {
		return nil, errors.New("vodURL and outputPath are required")
	}
	if strings.HasPrefix(url, "-") {
		return nil, errors.New("invalid vodURL")
	}
	return []string{"--no-progress", "-S", "res:720", "-o", out, url}, nil
}

// MediaDurationArgs builds the ffprobe arguments for reading format duration.
func MediaDurationArgs(filePath string) []string {
	return []string{
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=nw=1:nk=1",
		filePath,
	}
}

// SourceRangeArgs builds the bounded ffmpeg input-seeking prefix for VOD clips.
func SourceRangeArgs(videoPath string, startSec, durationSec float64) ([]string, error) {
	if strings.TrimSpace(videoPath) == "" {
		return nil, errors.New("videoPath is required")
	}
	if math.IsNaN(startSec) || math.IsInf(startSec, 0) || startSec < 0 {
		return nil, errors.New("startSec must be a finite non-negative number")
	}
	if math.IsNaN(durationSec) || math.IsInf(durationSec, 0) || durationSec <= 0 {
		return nil, errors.New("durationSec must be a finite positive number")
	}
	return []string{
		"-nostdin", "-loglevel", "error", "-y", "-threads", "2",
		"-ss", formatSecondsArg(startSec),
		"-i", videoPath,
		"-t", formatSecondsArg(durationSec),
	}, nil
}

// ExtractAudioSegmentArgs builds ffmpeg arguments to extract a mono 16kHz 40k MP3 audio window.
func ExtractAudioSegmentArgs(videoPath, audioPath string, startSec, durationSec float64) ([]string, error) {
	if strings.TrimSpace(audioPath) == "" {
		return nil, errors.New("audioPath is required")
	}
	prefix, err := SourceRangeArgs(videoPath, startSec, durationSec)
	if err != nil {
		return nil, err
	}
	return append(prefix, "-vn", "-ac", "1", "-ar", "16000", "-c:a", "libmp3lame", "-b:a", "40k", audioPath), nil
}

// RenderReviewWindowArgs builds ffmpeg arguments for the 3fps 480p clock-stamped review clip.
func RenderReviewWindowArgs(videoPath, outputPath string, startSec, durationSec float64) ([]string, error) {
	if strings.TrimSpace(outputPath) == "" {
		return nil, errors.New("outputPath is required")
	}
	prefix, err := SourceRangeArgs(videoPath, startSec, durationSec)
	if err != nil {
		return nil, err
	}
	return append(prefix,
		"-map", "0:v:0", "-map", "0:a:0",
		"-vf", "fps=3,scale=-2:'min(480,trunc(ih/2)*2)',"+clipClockFilter,
		"-c:v", "libx264", "-threads", "2", "-preset", "veryfast", "-crf", "29",
		"-maxrate", "500k", "-bufsize", "750k", "-pix_fmt", "yuv420p",
		"-ac", "1", "-ar", "16000", "-c:a", "aac", "-b:a", "40k",
		"-movflags", "+faststart", outputPath,
	), nil
}

// CutVideoSegmentArgs builds ffmpeg arguments for rendering a final clip preview segment.
func CutVideoSegmentArgs(videoPath, outputPath string, startSec, endSec float64) ([]string, error) {
	if strings.TrimSpace(outputPath) == "" {
		return nil, errors.New("outputPath is required")
	}
	if math.IsNaN(endSec) || math.IsInf(endSec, 0) || endSec <= startSec {
		return nil, errors.New("endSec must be greater than startSec")
	}
	prefix, err := SourceRangeArgs(videoPath, startSec, endSec-startSec)
	if err != nil {
		return nil, err
	}
	return append(prefix,
		"-map", "0:v:0", "-map", "0:a:0",
		"-c:v", "libx264", "-threads", "2", "-preset", "veryfast", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-movflags", "+faststart", outputPath,
	), nil
}

// ParseMediaDuration parses ffprobe's format=duration stdout output.
func ParseMediaDuration(raw string) (float64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, ErrInvalidDuration
	}
	sec, err := strconv.ParseFloat(trimmed, 64)
	if err != nil || math.IsNaN(sec) || math.IsInf(sec, 0) || sec <= 0 {
		return 0, ErrInvalidDuration
	}
	return sec, nil
}

// VerifyClipDuration verifies that actualSec matches expectedSec within VODDurationToleranceSec (0.5s).
func VerifyClipDuration(actualSec, expectedSec float64) error {
	if math.IsNaN(actualSec) || math.IsInf(actualSec, 0) ||
		math.IsNaN(expectedSec) || math.IsInf(expectedSec, 0) ||
		math.Abs(actualSec-expectedSec) > VODDurationToleranceSec {
		return ErrClipDurationMismatch
	}
	return nil
}

func (t *Toolkit) runVODCommand(ctx context.Context, name string, args []string, timeout time.Duration) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		if name == "yt-dlp" {
			if t.env != nil {
				timeout = VODDownloadTimeout(t.env.Vars)
			} else {
				timeout = DefaultVODDownloadTimeout
			}
		} else {
			if t.env != nil {
				timeout = VODCommandTimeout(t.env.Vars)
			} else {
				timeout = DefaultVODCommandTimeout
			}
		}
	}
	res, err := t.runner.Run(ctx, CommandSpec{
		Name:           name,
		Args:           args,
		Timeout:        timeout,
		MaxStdoutBytes: vodCommandCapBytes,
		TailStdout:     true,
		MaxStderrBytes: vodCommandCapBytes,
	})
	if err != nil {
		var cmdErr *CommandError
		if errors.As(err, &cmdErr) && cmdErr.Kind == ErrKindExit {
			if name == "yt-dlp" {
				return "", ErrVODDownloadFailed
			}
			return "", formatFFmpegError(name, err)
		}
		return "", err
	}
	return string(res.Stdout), nil
}

// DownloadVOD downloads a Twitch VOD capped at 720p via yt-dlp.
func (t *Toolkit) DownloadVOD(ctx context.Context, vodURL, outputPath string, timeout time.Duration) error {
	args, err := VODDownloadArgs(vodURL, outputPath)
	if err != nil {
		return err
	}
	_, err = t.runVODCommand(ctx, "yt-dlp", args, timeout)
	return err
}

// MediaDuration measures the container duration in seconds via ffprobe.
func (t *Toolkit) MediaDuration(ctx context.Context, filePath string, timeout time.Duration) (float64, error) {
	if strings.TrimSpace(filePath) == "" {
		return 0, errors.New("filePath is required")
	}
	out, err := t.runVODCommand(ctx, "ffprobe", MediaDurationArgs(filePath), timeout)
	if err != nil {
		return 0, err
	}
	return ParseMediaDuration(out)
}

// ExtractAudioSegment extracts a mono 16kHz 40k MP3 segment for audio analysis.
func (t *Toolkit) ExtractAudioSegment(ctx context.Context, videoPath, audioPath string, startSec, durationSec float64, timeout time.Duration) error {
	args, err := ExtractAudioSegmentArgs(videoPath, audioPath, startSec, durationSec)
	if err != nil {
		return err
	}
	_, err = t.runVODCommand(ctx, "ffmpeg", args, timeout)
	return err
}

// RenderReviewWindow renders a low-bitrate clock-stamped review clip for video verification.
func (t *Toolkit) RenderReviewWindow(ctx context.Context, videoPath, outputPath string, startSec, durationSec float64, timeout time.Duration) error {
	args, err := RenderReviewWindowArgs(videoPath, outputPath, startSec, durationSec)
	if err != nil {
		return err
	}
	_, err = t.runVODCommand(ctx, "ffmpeg", args, timeout)
	return err
}

// CutVideoSegment cuts [startSec, endSec] to outputPath and verifies the output
// duration matches (endSec - startSec) within 0.5 seconds.
func (t *Toolkit) CutVideoSegment(ctx context.Context, videoPath, outputPath string, startSec, endSec float64, timeout time.Duration) error {
	args, err := CutVideoSegmentArgs(videoPath, outputPath, startSec, endSec)
	if err != nil {
		return err
	}
	if _, err := t.runVODCommand(ctx, "ffmpeg", args, timeout); err != nil {
		return err
	}
	actual, err := t.MediaDuration(ctx, outputPath, timeout)
	if err != nil {
		return fmt.Errorf("verify cut video segment: %w", err)
	}
	return VerifyClipDuration(actual, endSec-startSec)
}
