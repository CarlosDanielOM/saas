package media

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type recordedVodCall struct {
	name string
	args []string
}

func TestVodArgumentBuilders(t *testing.T) {
	download := VodDownloadArgs("/tmp/out.mp4", "https://www.twitch.tv/videos/123")
	wantDownload := []string{"--no-progress", "-S", "res:720", "-o", "/tmp/out.mp4", "https://www.twitch.tv/videos/123"}
	if len(download) != len(wantDownload) {
		t.Fatalf("download args = %v", download)
	}
	for index := range wantDownload {
		if download[index] != wantDownload[index] {
			t.Fatalf("download args = %v; want %v", download, wantDownload)
		}
	}
	duration := MediaDurationArgs("/vod.mp4")
	wantDuration := []string{"-v", "error", "-show_entries", "format=duration", "-of", "default=nw=1:nk=1", "/vod.mp4"}
	if len(duration) != len(wantDuration) {
		t.Fatalf("duration args = %v", duration)
	}
	for index := range wantDuration {
		if duration[index] != wantDuration[index] {
			t.Fatalf("duration args = %v; want %v", duration, wantDuration)
		}
	}
	extract := ExtractAudioSegmentArgs("/vod.mp4", "/audio.mp3", 10, 2.5)
	for _, want := range []string{"-nostdin", "-loglevel", "error", "-y", "-threads", "2", "-ss", "10", "-i", "/vod.mp4", "-t", "2.5",
		"-vn", "-ac", "1", "-ar", "16000", "-c:a", "libmp3lame", "-b:a", "40k", "/audio.mp3"} {
		if !containsArg(extract, want) {
			t.Fatalf("extract args missing %q: %v", want, extract)
		}
	}
	render := RenderReviewWindowArgs("/vod.mp4", "/review.mp4", 10, 20)
	vf := argValue(render, "-vf")
	if !strings.HasPrefix(vf, "fps=3,scale=-2:'min(480,trunc(ih/2)*2)',drawtext=fontfile="+ClipClockFont) {
		t.Fatalf("render vf = %q", vf)
	}
	if !strings.Contains(vf, `text='%{eif\:t\:d}s'`) {
		t.Fatalf("render clock filter = %q", vf)
	}
	if argValue(render, "-c:v") != "libx264" || argValue(render, "-crf") != "29" || argValue(render, "-maxrate") != "500k" ||
		argValue(render, "-pix_fmt") != "yuv420p" || argValue(render, "-movflags") != "+faststart" {
		t.Fatalf("render codec args = %v", render)
	}
	cut := CutVideoSegmentArgs("/vod.mp4", "/cut.mp4", 10, 25)
	if argValue(cut, "-t") != "15" || argValue(cut, "-c:a") != "aac" || argValue(cut, "-pix_fmt") != "yuv420p" {
		t.Fatalf("cut args = %v", cut)
	}
}

func TestDownloadVodSuccessAndErrors(t *testing.T) {
	calls := make([]recordedVodCall, 0)
	runner := vodRunner{run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, recordedVodCall{name: name, args: append([]string(nil), args...)})
		return []byte("ok"), nil
	}}
	if err := downloadVodWith(context.Background(), runner, "https://www.twitch.tv/videos/1", "/out.mp4", time.Hour); err != nil {
		t.Fatalf("downloadVodWith: %v", err)
	}
	if len(calls) != 1 || calls[0].name != "yt-dlp" || calls[0].args[4] != "/out.mp4" || calls[0].args[5] != "https://www.twitch.tv/videos/1" {
		t.Fatalf("download calls = %+v", calls)
	}

	blockedCalls := 0
	blockedRunner := vodRunner{run: func(context.Context, string, ...string) ([]byte, error) {
		blockedCalls++
		return nil, nil
	}}
	for _, badURL := range []string{"", "-e", "--exec"} {
		if err := downloadVodWith(context.Background(), blockedRunner, badURL, "/out.mp4", time.Hour); err == nil || !strings.Contains(err.Error(), "Unable to download the Twitch VOD") {
			t.Fatalf("bad url %q error = %v", badURL, err)
		}
	}
	if blockedCalls != 0 {
		t.Fatalf("blocked URLs invoked runner %d times", blockedCalls)
	}

	exitRunner := vodRunner{run: func(context.Context, string, ...string) ([]byte, error) {
		return nil, &CommandError{Name: "yt-dlp", ExitCode: 1, Stderr: []byte("secret url details")}
	}}
	if err := downloadVodWith(context.Background(), exitRunner, "https://www.twitch.tv/videos/1", "/out.mp4", time.Hour); err == nil ||
		err.Error() != "Unable to download the Twitch VOD. Check that it is publicly accessible." {
		t.Fatalf("yt-dlp failure = %v", err)
	}

	timeoutRunner := vodRunner{run: func(context.Context, string, ...string) ([]byte, error) {
		return nil, context.DeadlineExceeded
	}}
	if err := downloadVodWith(context.Background(), timeoutRunner, "https://www.twitch.tv/videos/1", "/out.mp4", 90*time.Minute); err == nil ||
		!strings.Contains(err.Error(), "yt-dlp timed out after 5400000ms") {
		t.Fatalf("download timeout = %v", err)
	}
}

func TestMediaDurationAndCommandFailures(t *testing.T) {
	for _, stdout := range []string{" 12.5\n", "12.5"} {
		runner := vodRunner{run: func(context.Context, string, ...string) ([]byte, error) {
			return []byte(stdout), nil
		}}
		duration, err := mediaDurationWith(context.Background(), runner, "/vod.mp4", time.Minute)
		if err != nil || duration != 12.5 {
			t.Fatalf("mediaDurationWith(%q) = %v,%v", stdout, duration, err)
		}
	}
	for _, stdout := range []string{"", "0", "NaN", "Inf", "abc", "-1"} {
		runner := vodRunner{run: func(context.Context, string, ...string) ([]byte, error) {
			return []byte(stdout), nil
		}}
		if _, err := mediaDurationWith(context.Background(), runner, "/vod.mp4", time.Minute); err == nil ||
			err.Error() != "Could not measure the downloaded VOD" {
			t.Fatalf("bad duration %q error = %v", stdout, err)
		}
	}

	stderr := []byte("first " + strings.Repeat("é", 400) + " tail-🎬")
	runner := vodRunner{run: func(context.Context, string, ...string) ([]byte, error) {
		return nil, &CommandError{Name: "ffmpeg", ExitCode: 2, Stderr: stderr}
	}}
	err := extractAudioSegmentWith(context.Background(), runner, "/vod.mp4", "/audio.mp3", 1, 2, time.Minute)
	if err == nil {
		t.Fatal("ffmpeg failure must propagate")
	}
	if !strings.Contains(err.Error(), "ffmpeg exited with code 2.") || !strings.Contains(err.Error(), "tail-🎬") {
		t.Fatalf("ffmpeg failure text = %q", err)
	}
	if !utf8.ValidString(err.Error()) {
		t.Fatal("ffmpeg failure text must be valid UTF-8")
	}
	if len(err.Error()) > 700 {
		t.Fatalf("ffmpeg failure text is unbounded: %d bytes", len(err.Error()))
	}
	if !strings.Contains(err.Error(), "tail-🎬") {
		t.Fatal("stderr tail lost the final multibyte suffix")
	}
	parentCtx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	runner = vodRunner{run: func(context.Context, string, ...string) ([]byte, error) {
		called = true
		return nil, nil
	}}
	if _, err := mediaDurationWith(parentCtx, runner, "/vod.mp4", time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled duration error = %v", err)
	}
	if called {
		t.Fatal("canceled command must not run")
	}
}

func TestReviewWindowExtractAndCutOperations(t *testing.T) {
	calls := make([]recordedVodCall, 0)
	runner := vodRunner{run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, recordedVodCall{name: name, args: append([]string(nil), args...)})
		return nil, nil
	}}
	if err := extractAudioSegmentWith(context.Background(), runner, "/vod.mp4", "/audio.mp3", 10, 20, time.Minute); err != nil {
		t.Fatalf("extract: %v", err)
	}
	if err := renderReviewWindowWith(context.Background(), runner, "/vod.mp4", "/review.mp4", 10, 20, time.Minute); err != nil {
		t.Fatalf("render: %v", err)
	}
	if len(calls) != 2 || calls[0].name != "ffmpeg" || calls[1].name != "ffmpeg" {
		t.Fatalf("calls = %+v", calls)
	}
	if !strings.Contains(argValue(calls[1].args, "-vf"), "drawtext=") {
		t.Fatalf("render args = %v", calls[1].args)
	}

	// Cut invokes ffmpeg then ffprobe and accepts duration within 0.5 s.
	cutCalls := make([]recordedVodCall, 0)
	cutRunner := vodRunner{run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		cutCalls = append(cutCalls, recordedVodCall{name: name, args: append([]string(nil), args...)})
		if name == "ffprobe" {
			return []byte("10.4\n"), nil
		}
		return nil, nil
	}}
	if err := cutVideoSegmentWith(context.Background(), cutRunner, "/vod.mp4", "/cut.mp4", 10, 20, time.Minute); err != nil {
		t.Fatalf("cut success: %v", err)
	}
	if len(cutCalls) != 2 || cutCalls[0].name != "ffmpeg" || cutCalls[1].name != "ffprobe" ||
		argValue(cutCalls[1].args, "-show_entries") != "format=duration" {
		t.Fatalf("cut calls = %+v", cutCalls)
	}

	mismatchRunner := vodRunner{run: func(_ context.Context, name string, _ ...string) ([]byte, error) {
		if name == "ffprobe" {
			return []byte("10.6\n"), nil
		}
		return nil, nil
	}}
	if err := cutVideoSegmentWith(context.Background(), mismatchRunner, "/vod.mp4", "/cut.mp4", 10, 20, time.Minute); err == nil ||
		!strings.Contains(err.Error(), "does not match") {
		t.Fatalf("cut mismatch error = %v", err)
	}

	failRunner := vodRunner{run: func(context.Context, string, ...string) ([]byte, error) {
		return nil, &CommandError{Name: "ffmpeg", ExitCode: 1, Stderr: []byte("boom")}
	}}
	if err := cutVideoSegmentWith(context.Background(), failRunner, "/vod.mp4", "/cut.mp4", 10, 20, time.Minute); err == nil ||
		!strings.Contains(err.Error(), "ffmpeg exited with code 1.") {
		t.Fatalf("cut ffmpeg failure = %v", err)
	}
	timedOutRunner := vodRunner{run: func(context.Context, string, ...string) ([]byte, error) {
		return nil, context.DeadlineExceeded
	}}
	if err := extractAudioSegmentWith(context.Background(), timedOutRunner, "/vod.mp4", "/audio.mp3", 0, 1, 30*time.Minute); err == nil ||
		!strings.Contains(err.Error(), "ffmpeg timed out after 1800000ms") {
		t.Fatalf("ffmpeg timeout error = %v", err)
	}
}

func TestTempWorkDirCleanup(t *testing.T) {
	parent := t.TempDir()
	workDir, err := NewTempWorkDir(parent, "media-test-")
	if err != nil {
		t.Fatalf("NewTempWorkDir: %v", err)
	}
	if workDir.Path == "" || !strings.HasPrefix(workDir.Path, parent) {
		t.Fatalf("work dir path = %q", workDir.Path)
	}
	info, err := os.Stat(workDir.Path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("work dir mode = %o; want 700", info.Mode().Perm())
	}
	dirPath := workDir.Path
	nested := workDir.Join("nested", "file.txt")
	if err := os.MkdirAll(workDir.Join("nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nested, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := workDir.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(dirPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("work dir still exists after cleanup: %v", err)
	}
	if workDir.Path != "" {
		t.Fatalf("cleaned work dir path = %q; want empty", workDir.Path)
	}
	if err := workDir.Cleanup(); err != nil {
		t.Fatalf("second Cleanup: %v", err)
	}
	var nilDir *TempWorkDir
	if err := nilDir.Cleanup(); err != nil || nilDir.Join("a") != "" {
		t.Fatal("nil TempWorkDir must be safe")
	}
	if RecommendedDownloadTimeout != 3*time.Hour {
		t.Fatalf("RecommendedDownloadTimeout = %v", RecommendedDownloadTimeout)
	}
}
