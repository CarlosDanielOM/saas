package clips

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dimacron/internal/media"
)

func TestVodMediaCommandsAndDurationChecks(t *testing.T) {
	type call struct {
		name string
		args []string
	}
	var calls []call
	probeOutput := "12\n"
	mediaRunner := &VodMedia{
		Config: WorkflowConfig{DownloadTimeout: 3 * time.Hour, CommandTimeout: 30 * time.Minute},
		RunCommand: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, call{name: name, args: append([]string(nil), args...)})
			if name == "ffprobe" {
				return []byte(probeOutput), nil
			}
			return nil, nil
		},
	}
	if err := mediaRunner.DownloadVod(context.Background(), "https://www.twitch.tv/videos/123", "/tmp/vod.mp4"); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].name != "yt-dlp" || strings.Join(calls[0].args, "|") != "--no-progress|-S|res:720|-o|/tmp/vod.mp4|https://www.twitch.tv/videos/123" {
		t.Fatalf("yt-dlp args = %#v", calls[0])
	}
	if duration, err := mediaRunner.MediaDuration(context.Background(), "/tmp/vod.mp4"); err != nil || duration != 12 {
		t.Fatalf("duration = %v, %v", duration, err)
	}
	probeOutput = "abc"
	if _, err := mediaRunner.MediaDuration(context.Background(), "/tmp/vod.mp4"); err == nil || err.Error() != "Could not measure the downloaded VOD" {
		t.Fatalf("invalid probe error = %v", err)
	}
	probeOutput = "0"
	if _, err := mediaRunner.MediaDuration(context.Background(), "/tmp/vod.mp4"); err == nil {
		t.Fatal("zero duration should fail")
	}
	probeOutput = "12"
	calls = nil
	if err := mediaRunner.ExtractAudioSegment(context.Background(), "/tmp/vod.mp4", "/tmp/audio.mp3", 285, 318.25); err != nil {
		t.Fatal(err)
	}
	wantExtract := "-nostdin|-loglevel|error|-y|-threads|2|-ss|285|-i|/tmp/vod.mp4|-t|318.25|-vn|-ac|1|-ar|16000|-c:a|libmp3lame|-b:a|40k|/tmp/audio.mp3"
	if calls[0].name != "ffmpeg" || strings.Join(calls[0].args, "|") != wantExtract {
		t.Fatalf("extract args = %s", strings.Join(calls[0].args, "|"))
	}
	calls = nil
	if err := mediaRunner.RenderReviewWindow(context.Background(), "/tmp/vod.mp4", "/tmp/review.mp4", 152, 29.5); err != nil {
		t.Fatal(err)
	}
	renderArgs := strings.Join(calls[0].args, "|")
	if calls[0].name != "ffmpeg" || !strings.Contains(renderArgs, "-vf|fps=3,scale=-2:'min(480,trunc(ih/2)*2)',drawtext=fontfile=/app/clip-clock.ttf:fontsize=31:fontcolor=white:x=4:y=4:box=1:boxcolor=black@0.85:text='%{eif\\:t\\:d}s'") ||
		!strings.Contains(renderArgs, "-crf|29|-maxrate|500k|-bufsize|750k|-pix_fmt|yuv420p") ||
		!strings.Contains(renderArgs, "-c:a|aac|-b:a|40k|-movflags|+faststart|/tmp/review.mp4") {
		t.Fatalf("render args = %s", renderArgs)
	}
	calls = nil
	if err := mediaRunner.CutVideoSegment(context.Background(), "/tmp/vod.mp4", "/tmp/preview.mp4", 297, 309); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].name != "ffmpeg" || calls[1].name != "ffprobe" {
		t.Fatalf("cut calls = %#v", calls)
	}
	if strings.Join(calls[0].args, "|") != "-nostdin|-loglevel|error|-y|-threads|2|-ss|297|-i|/tmp/vod.mp4|-t|12|-map|0:v:0|-map|0:a:0|-c:v|libx264|-threads|2|-preset|veryfast|-pix_fmt|yuv420p|-c:a|aac|-movflags|+faststart|/tmp/preview.mp4" {
		t.Fatalf("cut args = %s", strings.Join(calls[0].args, "|"))
	}
	probeOutput = "11.5"
	if err := mediaRunner.CutVideoSegment(context.Background(), "/tmp/vod.mp4", "/tmp/preview.mp4", 297, 309); err != nil {
		t.Fatalf("within 0.5s tolerance should pass: %v", err)
	}
	probeOutput = "11.4"
	if err := mediaRunner.CutVideoSegment(context.Background(), "/tmp/vod.mp4", "/tmp/preview.mp4", 297, 309); err == nil ||
		err.Error() != "Clip preview duration does not match the verified range" {
		t.Fatalf("cut duration mismatch error = %v", err)
	}
}

func TestVodMediaErrorMessagesBoundStderrUTF8(t *testing.T) {
	failing := &VodMedia{
		Config: WorkflowConfig{DownloadTimeout: 3 * time.Hour, CommandTimeout: 30 * time.Minute},
		RunCommand: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "yt-dlp" {
				return nil, &media.CommandError{Name: name, ExitCode: 1, Stderr: []byte("private details")}
			}
			return nil, &media.CommandError{Name: name, ExitCode: 2, Stderr: []byte(strings.Repeat("é", 400))}
		},
	}
	if err := failing.DownloadVod(context.Background(), "url", "path"); err == nil ||
		err.Error() != "Unable to download the Twitch VOD. Check that it is publicly accessible." {
		t.Fatalf("yt-dlp error = %v", err)
	}
	_, err := failing.MediaDuration(context.Background(), "path")
	if err == nil || !strings.HasPrefix(err.Error(), "ffprobe exited with code 2. ") {
		t.Fatalf("ffprobe error = %v", err)
	}
	if strings.Contains(err.Error(), "\ufffd") {
		t.Fatalf("stderr tail split UTF-8 rune: %q", err.Error())
	}
	other := errors.New("not found")
	missing := &VodMedia{Config: WorkflowConfig{DownloadTimeout: time.Hour}, RunCommand: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return nil, other
	}}
	if err := missing.DownloadVod(context.Background(), "url", "path"); !errors.Is(err, other) {
		t.Fatalf("spawn error = %v", err)
	}
}
