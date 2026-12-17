package media

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ClipClockFont is the drawtext overlay font baked into the cron image for
// review windows.
const ClipClockFont = "/app/clip-clock.ttf"

const clipRecommendedDownloadTimeout = 3 * time.Hour

type vodRunner struct {
	run CommandFunc
}

func defaultVodRunner() vodRunner {
	return vodRunner{run: Command}
}

func formatNumberArg(value float64) string {
	if value == 0 {
		return "0"
	}
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// VodDownloadArgs builds the exact yt-dlp arguments used by the VOD clip
// workflow.
func VodDownloadArgs(outputPath, vodURL string) []string {
	return []string{"--no-progress", "-S", "res:720", "-o", outputPath, vodURL}
}

// MediaDurationArgs builds the bounded ffprobe duration query for a VOD file.
func MediaDurationArgs(file string) []string {
	return []string{"-v", "error", "-show_entries", "format=duration", "-of", "default=nw=1:nk=1", file}
}

// VodSourceRangeArgs builds the shared ffmpeg input/range arguments.
func VodSourceRangeArgs(videoPath string, startSeconds, durationSeconds float64) []string {
	return []string{
		"-nostdin", "-loglevel", "error", "-y", "-threads", "2",
		"-ss", formatNumberArg(startSeconds), "-i", videoPath, "-t", formatNumberArg(durationSeconds),
	}
}

// ExtractAudioSegmentArgs builds the mono 16 kHz MP3 audio-extraction command.
func ExtractAudioSegmentArgs(videoPath, audioPath string, startSeconds, durationSeconds float64) []string {
	args := VodSourceRangeArgs(videoPath, startSeconds, durationSeconds)
	return append(args, "-vn", "-ac", "1", "-ar", "16000", "-c:a", "libmp3lame", "-b:a", "40k", audioPath)
}

// RenderReviewWindowArgs builds the low-bitrate review clip command with a
// burned-in elapsed-seconds clock.
func RenderReviewWindowArgs(videoPath, outputPath string, startSeconds, durationSeconds float64) []string {
	clock := "drawtext=fontfile=" + ClipClockFont +
		":fontsize=31:fontcolor=white:x=4:y=4:box=1:boxcolor=black@0.85:text='%{eif\\:t\\:d}s'"
	args := VodSourceRangeArgs(videoPath, startSeconds, durationSeconds)
	return append(args,
		"-map", "0:v:0", "-map", "0:a:0",
		"-vf", "fps=3,scale=-2:'min(480,trunc(ih/2)*2)',"+clock,
		"-c:v", "libx264", "-threads", "2", "-preset", "veryfast", "-crf", "29",
		"-maxrate", "500k", "-bufsize", "750k", "-pix_fmt", "yuv420p",
		"-ac", "1", "-ar", "16000", "-c:a", "aac", "-b:a", "40k", "-movflags", "+faststart", outputPath,
	)
}

// CutVideoSegmentArgs builds the verified clip-cut command.
func CutVideoSegmentArgs(videoPath, outputPath string, startSeconds, endSeconds float64) []string {
	args := VodSourceRangeArgs(videoPath, startSeconds, endSeconds-startSeconds)
	return append(args,
		"-map", "0:v:0", "-map", "0:a:0",
		"-c:v", "libx264", "-threads", "2", "-preset", "veryfast", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-movflags", "+faststart", outputPath,
	)
}

func runVodCommand(ctx context.Context, runner vodRunner, name string, args []string, timeout time.Duration) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if cause := contextCause(ctx); cause != nil {
		return "", cause
	}
	callCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	stdout, err := runner.run(callCtx, name, args...)
	if err != nil {
		if parentCause := contextCause(ctx); parentCause != nil {
			return "", parentCause
		}
		if timeout > 0 && (callCtx.Err() != nil || errors.Is(err, context.DeadlineExceeded)) {
			return "", fmt.Errorf("%s timed out after %dms", name, timeout.Milliseconds())
		}
		var commandErr *CommandError
		if errors.As(err, &commandErr) {
			if name == "yt-dlp" {
				return "", errors.New("Unable to download the Twitch VOD. Check that it is publicly accessible.")
			}
			stderrTail := TailUTF8(commandErr.Stderr, 500)
			if commandErr.Signal != "" {
				return "", fmt.Errorf("%s exited with code %s. %s", name, commandErr.Signal, stderrTail)
			}
			return "", fmt.Errorf("%s exited with code %d. %s", name, commandErr.ExitCode, stderrTail)
		}
		return "", err
	}
	return string(stdout), nil
}

// DownloadVod downloads a public Twitch VOD with yt-dlp into outputPath. The
// caller owns URL validation; this function rejects empty and option-like
// URLs, never invokes a shell, and passes arguments directly.
func DownloadVod(ctx context.Context, vodURL, outputPath string, timeout time.Duration) error {
	return downloadVodWith(ctx, defaultVodRunner(), vodURL, outputPath, timeout)
}

func downloadVodWith(ctx context.Context, runner vodRunner, vodURL, outputPath string, timeout time.Duration) error {
	if vodURL == "" || strings.HasPrefix(vodURL, "-") {
		return errors.New("Unable to download the Twitch VOD. Check that it is publicly accessible.")
	}
	_, err := runVodCommand(ctx, runner, "yt-dlp", VodDownloadArgs(outputPath, vodURL), timeout)
	return err
}

// MediaDuration measures a downloaded VOD with ffprobe and returns seconds.
func MediaDuration(ctx context.Context, file string, timeout time.Duration) (float64, error) {
	return mediaDurationWith(ctx, defaultVodRunner(), file, timeout)
}

func mediaDurationWith(ctx context.Context, runner vodRunner, file string, timeout time.Duration) (float64, error) {
	stdout, err := runVodCommand(ctx, runner, "ffprobe", MediaDurationArgs(file), timeout)
	if err != nil {
		return 0, err
	}
	raw := strings.TrimSpace(stdout)
	seconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
		return 0, errors.New("Could not measure the downloaded VOD")
	}
	return seconds, nil
}

// ExtractAudioSegment extracts a mono 16 kHz 40 kbps MP3 segment from a VOD.
func ExtractAudioSegment(ctx context.Context, videoPath, audioPath string, startSeconds, durationSeconds float64, timeout time.Duration) error {
	return extractAudioSegmentWith(ctx, defaultVodRunner(), videoPath, audioPath, startSeconds, durationSeconds, timeout)
}

func extractAudioSegmentWith(ctx context.Context, runner vodRunner, videoPath, audioPath string, startSeconds, durationSeconds float64, timeout time.Duration) error {
	_, err := runVodCommand(ctx, runner, "ffmpeg",
		ExtractAudioSegmentArgs(videoPath, audioPath, startSeconds, durationSeconds), timeout)
	return err
}

// RenderReviewWindow renders the small review clip with a burned-in clock.
func RenderReviewWindow(ctx context.Context, videoPath, outputPath string, startSeconds, durationSeconds float64, timeout time.Duration) error {
	return renderReviewWindowWith(ctx, defaultVodRunner(), videoPath, outputPath, startSeconds, durationSeconds, timeout)
}

func renderReviewWindowWith(ctx context.Context, runner vodRunner, videoPath, outputPath string, startSeconds, durationSeconds float64, timeout time.Duration) error {
	_, err := runVodCommand(ctx, runner, "ffmpeg",
		RenderReviewWindowArgs(videoPath, outputPath, startSeconds, durationSeconds), timeout)
	return err
}

// CutVideoSegment cuts a verified clip and checks its ffprobe duration is
// within 0.5 seconds of the requested range.
func CutVideoSegment(ctx context.Context, videoPath, outputPath string, startSeconds, endSeconds float64, timeout time.Duration) error {
	return cutVideoSegmentWith(ctx, defaultVodRunner(), videoPath, outputPath, startSeconds, endSeconds, timeout)
}

func cutVideoSegmentWith(ctx context.Context, runner vodRunner, videoPath, outputPath string, startSeconds, endSeconds float64, timeout time.Duration) error {
	if _, err := runVodCommand(ctx, runner, "ffmpeg",
		CutVideoSegmentArgs(videoPath, outputPath, startSeconds, endSeconds), timeout); err != nil {
		return err
	}
	duration, err := mediaDurationWith(ctx, runner, outputPath, timeout)
	if err != nil {
		return err
	}
	if math.Abs(duration-(endSeconds-startSeconds)) > 0.5 {
		return errors.New("Clip preview duration does not match the verified range")
	}
	return nil
}

// TempWorkDir is an isolated 0700 temporary directory for one media/VOD job.
// Call Cleanup (typically deferred) to remove it recursively.
type TempWorkDir struct {
	Path string
}

// NewTempWorkDir creates a temporary directory under parent with prefix.
func NewTempWorkDir(parent, prefix string) (*TempWorkDir, error) {
	directory, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return nil, err
	}
	return &TempWorkDir{Path: directory}, nil
}

// Join resolves a path inside the work directory.
func (d *TempWorkDir) Join(elem ...string) string {
	if d == nil {
		return ""
	}
	parts := append([]string{d.Path}, elem...)
	return filepath.Join(parts...)
}

// Cleanup removes the work directory and all files inside it. It is
// idempotent; an already-cleaned directory returns nil.
func (d *TempWorkDir) Cleanup() error {
	if d == nil || d.Path == "" {
		return nil
	}
	if err := os.RemoveAll(d.Path); err != nil {
		return err
	}
	d.Path = ""
	return nil
}

// RecommendedDownloadTimeout is the default VOD download timeout from
// vod_clip_recommendation_runner.ts (3 hours).
const RecommendedDownloadTimeout = clipRecommendedDownloadTimeout
