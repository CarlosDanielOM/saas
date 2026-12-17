package media

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type recordedProbeCall struct {
	name string
	args []string
	env  []string
}

func newFakeProbeRuntime(stdout string, runErr error, calls *[]recordedProbeCall) probeRuntime {
	fixed := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	return probeRuntime{
		run: func(_ context.Context, name string, args []string, env []string) ([]byte, error) {
			*calls = append(*calls, recordedProbeCall{
				name: name,
				args: append([]string(nil), args...),
				env:  append([]string(nil), env...),
			})
			return []byte(stdout), runErr
		},
		now: func() time.Time { return fixed },
	}
}

func probeTestFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProbeMediaFileParsesFieldsAndBounds(t *testing.T) {
	path := probeTestFile(t, "movie.mp4", append(isoBox("moov", 8, 8), isoBox("mdat", 8, 8)...))
	payload := map[string]any{
		"streams": []any{
			map[string]any{"codec_type": "video", "codec_name": "mjpeg", "disposition": map[string]any{"attached_pic": 1}},
			map[string]any{
				"codec_type": "video", "codec_name": "h264", "profile": "High", "pix_fmt": "yuv420p10le",
				"width": 1920, "height": 1080, "sample_aspect_ratio": "1:1",
				"avg_frame_rate": "30000/1001", "r_frame_rate": "30/1", "duration": "8.5", "nb_frames": "255",
				"color_transfer": "smpte2084", "color_primaries": "bt2020", "color_space": "bt2020nc",
				"tags": map[string]any{"alpha_mode": "1"},
				"side_data_list": []any{
					map[string]any{"rotation": 90},
					map[string]any{"side_data_type": "DOVI configuration"},
				},
				"disposition": map[string]any{"attached_pic": 0},
			},
			map[string]any{
				"codec_type": "audio", "codec_name": "aac", "profile": "LC", "channels": 2, "bit_rate": "160000",
			},
		},
		"format": map[string]any{
			"format_name": MOVFormat, "duration": "8.5", "bit_rate": "3000000", "size": "3187500",
			"tags": map[string]any{"major_brand": "isom"},
		},
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	calls := make([]recordedProbeCall, 0)
	runtime := newFakeProbeRuntime(string(encoded), nil, &calls)
	result, err := probeWith(context.Background(), path, ProbeOptions{Timeout: time.Second, MimeType: "video/mp4", FileName: "movie.mp4"}, "file,pipe", false, runtime)
	if err != nil {
		t.Fatalf("probeWith: %v", err)
	}
	if result.FormatName != MOVFormat || result.Container != "mp4" {
		t.Fatalf("format/container = %q/%q", result.FormatName, result.Container)
	}
	if result.VCodec != "h264" || result.VProfile != "High" || result.PixFmt != "yuv420p10le" {
		t.Fatalf("video codec fields = %+v", result)
	}
	if result.ACodec != "aac" || result.AProfile != "LC" || result.AChannels == nil || *result.AChannels != 2 {
		t.Fatalf("audio fields = %+v", result)
	}
	if result.AudioBitrateKbps == nil || *result.AudioBitrateKbps != 160 {
		t.Fatalf("audio bitrate = %v", result.AudioBitrateKbps)
	}
	if result.CodedWidth == nil || *result.CodedWidth != 1920 || result.CodedHeight == nil || *result.CodedHeight != 1080 {
		t.Fatalf("coded size = %v x %v", result.CodedWidth, result.CodedHeight)
	}
	if result.Rotation == nil || *result.Rotation != 90 {
		t.Fatalf("rotation = %v", result.Rotation)
	}
	if result.Width == nil || *result.Width != 1080 || result.Height == nil || *result.Height != 1920 {
		t.Fatalf("display size = %v x %v", result.Width, result.Height)
	}
	if result.FPS == nil || *result.FPS < 29.96 || *result.FPS > 29.98 {
		t.Fatalf("fps = %v", result.FPS)
	}
	if result.BitrateKbps == nil || *result.BitrateKbps != 3000 {
		t.Fatalf("bitrate = %v", result.BitrateKbps)
	}
	if result.DurationSec == nil || *result.DurationSec != 8.5 {
		t.Fatalf("duration = %v", result.DurationSec)
	}
	if result.MoovAtEnd == nil || *result.MoovAtEnd {
		t.Fatalf("moovAtEnd = %v; want false", result.MoovAtEnd)
	}
	if !result.Alpha || !result.HDR || !result.HasDolbyVision {
		t.Fatalf("alpha/hdr/dovi = %v/%v/%v", result.Alpha, result.HDR, result.HasDolbyVision)
	}
	if result.ColorTransfer != "smpte2084" || result.ColorPrimaries != "bt2020" || result.ColorSpace != "bt2020nc" {
		t.Fatalf("color fields = %+v", result)
	}
	if result.Frames == nil || *result.Frames != 255 {
		t.Fatalf("frames = %v", result.Frames)
	}
	fixed := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	if !result.ProbedAt.Equal(fixed) {
		t.Fatalf("probedAt = %v", result.ProbedAt)
	}
	if len(calls) != 1 || calls[0].name != "ffprobe" || calls[0].env != nil {
		t.Fatalf("calls = %+v", calls)
	}
	args := calls[0].args
	if argValue(args, "-protocol_whitelist") != "file,pipe" || argValue(args, "-format_whitelist") != strings.Join(supportedFormats, ",") {
		t.Fatalf("probe whitelist args = %v", args)
	}
	expectedPath, _ := filepath.Abs(path)
	if argValue(args, "-i") != expectedPath {
		t.Fatalf("probe input = %q; want %q", argValue(args, "-i"), expectedPath)
	}
}

func TestProbeWorkerFileUsesMarkerEnvironmentAndFileProtocol(t *testing.T) {
	path := probeTestFile(t, "clip.webm", make([]byte, 16))
	payload := map[string]any{
		"streams": []any{
			map[string]any{"codec_type": "video", "codec_name": "vp9", "width": 640, "height": 480, "avg_frame_rate": "30/1"},
		},
		"format": map[string]any{"format_name": MatroskaFormat, "duration": "5"},
	}
	encoded, _ := json.Marshal(payload)
	calls := make([]recordedProbeCall, 0)
	runtime := newFakeProbeRuntime(string(encoded), nil, &calls)
	result, err := probeWith(context.Background(), path, ProbeOptions{Timeout: time.Second}, "file", true, runtime)
	if err != nil {
		t.Fatalf("probeWith: %v", err)
	}
	if result.Container != "matroska" || result.VCodec != "vp9" || result.DurationSec == nil || *result.DurationSec != 5 {
		t.Fatalf("worker probe result = %+v", result)
	}
	if len(calls) != 1 || argValue(calls[0].args, "-protocol_whitelist") != "file" {
		t.Fatalf("worker probe calls = %+v", calls)
	}
	foundMarker := false
	for _, entry := range calls[0].env {
		if entry == MediaChildMarker {
			foundMarker = true
		}
	}
	if !foundMarker {
		t.Fatalf("worker probe environment lacks %s", MediaChildMarker)
	}
}

func TestProbeMediaErrorCases(t *testing.T) {
	path := probeTestFile(t, "unknown.bin", make([]byte, 16))
	t.Run("svg rejected without running ffprobe", func(t *testing.T) {
		calls := make([]recordedProbeCall, 0)
		runtime := newFakeProbeRuntime("", errors.New("must not run"), &calls)
		_, err := probeWith(context.Background(), path, ProbeOptions{Timeout: time.Second, FileName: "art.SVGZ"}, "file,pipe", false, runtime)
		var probeErr *MediaProbeError
		if !errors.As(err, &probeErr) || probeErr.Code != ProbeErrorUnsupported || !strings.Contains(err.Error(), "SVG") {
			t.Fatalf("SVG error = %v", err)
		}
		if len(calls) != 0 {
			t.Fatal("SVG must not invoke ffprobe")
		}
	})
	t.Run("playlist rejected without running ffprobe", func(t *testing.T) {
		playlistPath := probeTestFile(t, "playlist.mp4", []byte("#EXTM3U\n#EXTINF:1,\n"))
		calls := make([]recordedProbeCall, 0)
		runtime := newFakeProbeRuntime("", errors.New("must not run"), &calls)
		_, err := probeWith(context.Background(), playlistPath, ProbeOptions{Timeout: time.Second}, "file,pipe", false, runtime)
		var probeErr *MediaProbeError
		if !errors.As(err, &probeErr) || probeErr.Code != ProbeErrorUnsupported || !strings.Contains(err.Error(), "Playlist") {
			t.Fatalf("playlist error = %v", err)
		}
		if len(calls) != 0 {
			t.Fatal("playlist must not invoke ffprobe")
		}
	})
	t.Run("whitelist rejection", func(t *testing.T) {
		calls := make([]recordedProbeCall, 0)
		runtime := newFakeProbeRuntime("", &CommandError{Name: "ffprobe", ExitCode: 1, Stderr: []byte("Protocol http not on whitelist 'file,pipe'")}, &calls)
		_, err := probeWith(context.Background(), path, ProbeOptions{Timeout: time.Second}, "file,pipe", false, runtime)
		var probeErr *MediaProbeError
		if !errors.As(err, &probeErr) || probeErr.Code != ProbeErrorUnsupported {
			t.Fatalf("whitelist error = %v", err)
		}
	})
	t.Run("unsupported container", func(t *testing.T) {
		calls := make([]recordedProbeCall, 0)
		runtime := newFakeProbeRuntime(`{"format":{"format_name":"mpegts"},"streams":[{"codec_type":"video","codec_name":"h264"}]}`, nil, &calls)
		_, err := probeWith(context.Background(), path, ProbeOptions{Timeout: time.Second}, "file,pipe", false, runtime)
		var probeErr *MediaProbeError
		if !errors.As(err, &probeErr) || probeErr.Code != ProbeErrorUnsupported {
			t.Fatalf("unsupported container error = %v", err)
		}
	})
	t.Run("invalid json", func(t *testing.T) {
		calls := make([]recordedProbeCall, 0)
		runtime := newFakeProbeRuntime("{not json", nil, &calls)
		_, err := probeWith(context.Background(), path, ProbeOptions{Timeout: time.Second}, "file,pipe", false, runtime)
		var probeErr *MediaProbeError
		if !errors.As(err, &probeErr) || probeErr.Code != ProbeErrorInvalid {
			t.Fatalf("invalid json error = %v", err)
		}
	})
	t.Run("no playable stream", func(t *testing.T) {
		calls := make([]recordedProbeCall, 0)
		runtime := newFakeProbeRuntime(`{"format":{"format_name":"`+MOVFormat+`"},"streams":[]}`, nil, &calls)
		_, err := probeWith(context.Background(), path, ProbeOptions{Timeout: time.Second}, "file,pipe", false, runtime)
		var probeErr *MediaProbeError
		if !errors.As(err, &probeErr) || probeErr.Code != ProbeErrorInvalid {
			t.Fatalf("no stream error = %v", err)
		}
	})
	t.Run("runtime ENOENT propagates", func(t *testing.T) {
		calls := make([]recordedProbeCall, 0)
		runtime := newFakeProbeRuntime("", &os.PathError{Op: "start", Path: "ffprobe", Err: syscall.ENOENT}, &calls)
		_, err := probeWith(context.Background(), path, ProbeOptions{Timeout: time.Second}, "file,pipe", false, runtime)
		var probeErr *MediaProbeError
		if errors.As(err, &probeErr) {
			t.Fatalf("ENOENT must stay a runtime error, got %v", err)
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ENOENT error = %v", err)
		}
	})
	t.Run("timeout maps to probe timeout", func(t *testing.T) {
		timeoutRuntime := probeRuntime{
			run: func(ctx context.Context, _ string, _ []string, _ []string) ([]byte, error) {
				<-ctx.Done()
				return nil, contextCause(ctx)
			},
			now: time.Now,
		}
		_, err := probeWith(context.Background(), path, ProbeOptions{Timeout: time.Nanosecond}, "file,pipe", false, timeoutRuntime)
		var probeErr *MediaProbeError
		if !errors.As(err, &probeErr) || probeErr.Code != ProbeErrorTimeout {
			t.Fatalf("timeout error = %v", err)
		}
	})
}

func TestProbeHeaderFastPaths(t *testing.T) {
	webp, _ := buildAnimatedWebP()
	webpPath := probeTestFile(t, "animated.webp", webp)
	calls := make([]recordedProbeCall, 0)
	runtime := newFakeProbeRuntime("", errors.New("must not run"), &calls)
	result, err := probeWith(context.Background(), webpPath, ProbeOptions{Timeout: time.Second}, "file,pipe", false, runtime)
	if err != nil {
		t.Fatalf("animated WebP header probe: %v", err)
	}
	if len(calls) != 0 {
		t.Fatal("animated WebP header facts must avoid ffprobe")
	}
	if result.FormatName != "webp_pipe" || result.Container != "image" || result.VCodec != "webp" {
		t.Fatalf("animated WebP result = %+v", result)
	}
	if result.Width == nil || *result.Width != 321 || result.Height == nil || *result.Height != 240 {
		t.Fatalf("animated WebP size = %v x %v", result.Width, result.Height)
	}
	if !result.Alpha || !result.Animated || result.Frames == nil || *result.Frames != 2 {
		t.Fatalf("animated WebP flags = %+v", result)
	}
	if len(result.FrameDurationsMs) != 2 || result.FrameDurationsMs[0] != 100 || result.FrameDurationsMs[1] != 200 {
		t.Fatalf("animated WebP durations = %v", result.FrameDurationsMs)
	}
	if result.DurationSec == nil || math.Abs(*result.DurationSec-0.3) > 1e-9 {
		t.Fatalf("animated WebP duration = %v; want 0.3", result.DurationSec)
	}

	pngPath := probeTestFile(t, "huge.png", pngHeader(9000, 10, 2))
	calls = calls[:0]
	result, err = probeWith(context.Background(), pngPath, ProbeOptions{Timeout: time.Second}, "file,pipe", false, runtime)
	if err != nil {
		t.Fatalf("oversized PNG header probe: %v", err)
	}
	if len(calls) != 0 {
		t.Fatal("oversized image header facts must avoid ffprobe")
	}
	if result.FormatName != "png_pipe" || result.Container != "image" || result.VCodec != "png" {
		t.Fatalf("oversized PNG result = %+v", result)
	}
	if result.Width == nil || *result.Width != 9000 || result.Frames == nil || *result.Frames != 1 || result.Animated {
		t.Fatalf("oversized PNG facts = %+v", result)
	}
}

func TestProbeContainerFor(t *testing.T) {
	headers := MediaHeaders{}
	if got := containerFor(MOVFormat, MediaHeaders{ISOBrand: "qt  "}, nil, ProbeOptions{}); got != "mov" {
		t.Fatalf("qt brand container = %q", got)
	}
	if got := containerFor(MOVFormat, headers, nil, ProbeOptions{FileName: "clip.MOV"}); got != "mov" {
		t.Fatalf(".MOV filename container = %q", got)
	}
	if got := containerFor(MOVFormat, headers, nil, ProbeOptions{MimeType: "video/quicktime"}); got != "mov" {
		t.Fatalf("quicktime mime container = %q", got)
	}
	if got := containerFor(MOVFormat, MediaHeaders{ISOBrand: "3gp4"}, nil, ProbeOptions{}); got != "other" {
		t.Fatalf("3gp brand container = %q", got)
	}
	if got := containerFor(MOVFormat, MediaHeaders{ISOBrand: "isom"}, nil, ProbeOptions{}); got != "mp4" {
		t.Fatalf("isom brand container = %q", got)
	}
	if got := containerFor(MatroskaFormat, MediaHeaders{EBMLType: "webm"}, nil, ProbeOptions{}); got != "webm" {
		t.Fatalf("webm container = %q", got)
	}
	if got := containerFor(MatroskaFormat, headers, nil, ProbeOptions{}); got != "matroska" {
		t.Fatalf("matroska container = %q", got)
	}
	for format, want := range map[string]string{"avi": "avi", "flv": "flv", "asf": "asf", "gif": "gif", "apng": "apng", "png_pipe": "image"} {
		if got := containerFor(format, headers, nil, ProbeOptions{}); got != want {
			t.Fatalf("containerFor(%q) = %q; want %q", format, got, want)
		}
	}
}

func TestPublicProbeSVGDoesNotSpawn(t *testing.T) {
	_, err := ProbeMediaFile(context.Background(), "/nonexistent/file.svg", ProbeOptions{Timeout: time.Second, FileName: "file.svg"})
	var probeErr *MediaProbeError
	if !errors.As(err, &probeErr) || probeErr.Code != ProbeErrorUnsupported {
		t.Fatalf("public SVG error = %v", err)
	}
}
