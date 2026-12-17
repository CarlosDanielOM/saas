package clips

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/media"
)

// MediaOperations is the bounded process boundary used by the clip workflow.
type MediaOperations interface {
	DownloadVod(ctx context.Context, vodURL, outputPath string) error
	MediaDuration(ctx context.Context, file string) (float64, error)
	ExtractAudioSegment(ctx context.Context, videoPath, audioPath string, start, duration float64) error
	RenderReviewWindow(ctx context.Context, videoPath, outputPath string, start, duration float64) error
	CutVideoSegment(ctx context.Context, videoPath, outputPath string, start, end float64) error
}

// VodMedia is the real yt-dlp/ffprobe/ffmpeg implementation over
// internal/media.Command. Timeouts come from WorkflowConfig.
type VodMedia struct {
	Config     WorkflowConfig
	RunCommand media.CommandFunc // optional test hook; nil uses media.Command
}

func (m *VodMedia) command(ctx context.Context, name string, args []string, timeout time.Duration) (string, error) {
	run := m.RunCommand
	if run == nil {
		run = media.Command
	}
	ctx = ensureContext(ctx)
	runCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	stdout, err := run(runCtx, name, args...)
	if err == nil {
		return string(stdout), nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if timeout > 0 && errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return "", fmt.Errorf("%s timed out after %dms", name, timeout.Milliseconds())
	}
	var commandErr *media.CommandError
	if errors.As(err, &commandErr) {
		if name == "yt-dlp" {
			return "", errors.New("Unable to download the Twitch VOD. Check that it is publicly accessible.")
		}
		stderr := media.TailUTF8(commandErr.Stderr, 500)
		return "", fmt.Errorf("%s exited with code %d. %s", name, commandErr.ExitCode, stderr)
	}
	return "", err
}

func formatNumber(value float64) string {
	return FormatJSNumber(value)
}

func sourceRangeArgs(videoPath string, startSeconds, durationSeconds float64) []string {
	return []string{
		"-nostdin", "-loglevel", "error", "-y", "-threads", "2",
		"-ss", formatNumber(startSeconds), "-i", videoPath, "-t", formatNumber(durationSeconds),
	}
}

// DownloadVod ports downloadVod.
func (m *VodMedia) DownloadVod(ctx context.Context, vodURL, outputPath string) error {
	_, err := m.command(ctx, "yt-dlp", []string{"--no-progress", "-S", "res:720", "-o", outputPath, vodURL}, m.Config.DownloadTimeout)
	return err
}

// MediaDuration ports mediaDuration.
func (m *VodMedia) MediaDuration(ctx context.Context, file string) (float64, error) {
	raw, err := m.command(ctx, "ffprobe", []string{
		"-v", "error", "-show_entries", "format=duration", "-of", "default=nw=1:nk=1", file,
	}, m.Config.CommandTimeout)
	if err != nil {
		return 0, err
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, errors.New("Could not measure the downloaded VOD")
	}
	seconds, err := strconv.ParseFloat(trimmed, 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
		return 0, errors.New("Could not measure the downloaded VOD")
	}
	return seconds, nil
}

// ExtractAudioSegment ports extractAudioSegment.
func (m *VodMedia) ExtractAudioSegment(ctx context.Context, videoPath, audioPath string, start, duration float64) error {
	args := sourceRangeArgs(videoPath, start, duration)
	args = append(args, "-vn", "-ac", "1", "-ar", "16000", "-c:a", "libmp3lame", "-b:a", "40k", audioPath)
	_, err := m.command(ctx, "ffmpeg", args, m.Config.CommandTimeout)
	return err
}

// RenderReviewWindow ports renderReviewWindow, including the clock drawtext.
func (m *VodMedia) RenderReviewWindow(ctx context.Context, videoPath, outputPath string, start, duration float64) error {
	const clock = "drawtext=fontfile=/app/clip-clock.ttf:fontsize=31:fontcolor=white:x=4:y=4:box=1:boxcolor=black@0.85:text='%{eif\\:t\\:d}s'"
	args := sourceRangeArgs(videoPath, start, duration)
	args = append(args,
		"-map", "0:v:0", "-map", "0:a:0",
		"-vf", "fps=3,scale=-2:'min(480,trunc(ih/2)*2)',"+clock,
		"-c:v", "libx264", "-threads", "2", "-preset", "veryfast", "-crf", "29",
		"-maxrate", "500k", "-bufsize", "750k", "-pix_fmt", "yuv420p",
		"-ac", "1", "-ar", "16000", "-c:a", "aac", "-b:a", "40k", "-movflags", "+faststart", outputPath,
	)
	_, err := m.command(ctx, "ffmpeg", args, m.Config.CommandTimeout)
	return err
}

// CutVideoSegment ports cutVideoSegment, including the duration check.
func (m *VodMedia) CutVideoSegment(ctx context.Context, videoPath, outputPath string, start, end float64) error {
	args := sourceRangeArgs(videoPath, start, end-start)
	args = append(args,
		"-map", "0:v:0", "-map", "0:a:0",
		"-c:v", "libx264", "-threads", "2", "-preset", "veryfast", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-movflags", "+faststart", outputPath,
	)
	if _, err := m.command(ctx, "ffmpeg", args, m.Config.CommandTimeout); err != nil {
		return err
	}
	duration, err := m.MediaDuration(ctx, outputPath)
	if err != nil {
		return err
	}
	if math.Abs(duration-(end-start)) > 0.5 {
		return errors.New("Clip preview duration does not match the verified range")
	}
	return nil
}
