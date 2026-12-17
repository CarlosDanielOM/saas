package media

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"dimacron/internal/core"
)

type fakeRunner struct {
	calls []CommandSpec
	fn    func(ctx context.Context, spec CommandSpec) (CommandResult, error)
}

func (f *fakeRunner) Run(ctx context.Context, spec CommandSpec) (CommandResult, error) {
	f.calls = append(f.calls, spec)
	if f.fn == nil {
		return CommandResult{}, nil
	}
	return f.fn(ctx, spec)
}

type staticClock struct {
	now time.Time
}

func (c staticClock) Now() time.Time                             { return c.now }
func (c staticClock) After(time.Duration) <-chan time.Time       { return make(chan time.Time) }
func (c staticClock) Sleep(context.Context, time.Duration) error { return nil }

func TestProbeValidationAndErrorMapping(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	clk := staticClock{now: time.Unix(1700000123, 0).UTC()}

	t.Run("SVG, playlist, animated WebP, and oversized PNG short-circuit ffprobe", func(t *testing.T) {
		runner := &fakeRunner{fn: func(context.Context, CommandSpec) (CommandResult, error) {
			t.Fatalf("ffprobe must not be invoked")
			return CommandResult{}, nil
		}}
		tk := New(nil, WithRunner(runner), WithClock(clk))

		// SVG rejected before disk read
		if _, err := tk.ProbeWorkerFile(ctx, filepath.Join(dir, "icon.svg"), ProbeOptions{FileName: "icon.svg"}); !IsProbeError(err, ProbeErrUnsupported) {
			t.Fatalf("expected ProbeErrUnsupported for svg, got %v", err)
		}

		// Playlist with BOM rejected
		pl := filepath.Join(dir, "disguised.mp4")
		if err := os.WriteFile(pl, append(append([]byte(nil), utf8BOM...), []byte("#EXTM3U\nhttp://evil")...), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := tk.ProbeWorkerFile(ctx, pl, ProbeOptions{FileName: "disguised.mp4"}); !IsProbeError(err, ProbeErrUnsupported) {
			t.Fatalf("expected ProbeErrUnsupported for playlist, got %v", err)
		}

		// Animated WebP returns header probe without ffprobe
		animPath := filepath.Join(dir, "anim.webp")
		for _, alpha := range []bool{true, false} {
			if err := os.WriteFile(animPath, buildWebP(300, 200, alpha, true, []int{100, 200}), 0o600); err != nil {
				t.Fatal(err)
			}
			p, err := tk.ProbeWorkerFile(ctx, animPath, ProbeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if p.FormatName != "webp_pipe" || p.Container != ContainerImage || p.VCodec != "webp" ||
				!p.Animated || p.Alpha != alpha || p.Width != 300 || p.Height != 200 ||
				p.Frames == nil || *p.Frames != 2 || !slices.Equal(p.FrameDurationsMs, []float64{100, 200}) {
				t.Fatalf("unexpected animated WebP probe (alpha=%t): %+v", alpha, p)
			}
			// probe.ts adds each frame in seconds, so the float64 sum is one ULP above 0.3.
			const wantDuration = 0.30000000000000004
			if p.DurationSec == nil {
				t.Fatal("missing animated WebP duration")
			}
			if *p.DurationSec != wantDuration {
				t.Fatalf("animated WebP duration = %.17g, want %.17g", *p.DurationSec, wantDuration)
			}
		}

		// Oversized PNG returns header probe without ffprobe
		bigPNG := filepath.Join(dir, "oversized.png")
		if err := os.WriteFile(bigPNG, buildPNG(9000, 100, 6), 0o600); err != nil {
			t.Fatal(err)
		}
		pBig, err := tk.ProbeWorkerFile(ctx, bigPNG, ProbeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if pBig.Width != 9000 || pBig.Height != 100 || !pBig.Alpha || pBig.Container != ContainerImage {
			t.Fatalf("unexpected oversized png probe: %+v", pBig)
		}
	})

	t.Run("full ffprobe parsing with rotation, SAR, HDR, DOVI, attached_pic, moov, multibyte path", func(t *testing.T) {
		mp4Path := filepath.Join(dir, "vídeo-日本語.mp4")
		ftypIsom := []byte{0, 0, 0, 16, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 0, 0}
		rawMP4 := append(append(ftypIsom, mp4Box("moov", 8, 0)...), mp4Box("mdat", 8, 0)...)
		if err := os.WriteFile(mp4Path, rawMP4, 0o600); err != nil {
			t.Fatal(err)
		}

		payload := map[string]any{
			"format": map[string]any{
				"format_name": MovFormat,
				"duration":    "12.5",
				"size":        "1562500",
				"tags":        map[string]string{"major_brand": "isom"},
			},
			"streams": []map[string]any{
				{"codec_type": "video", "codec_name": "mjpeg", "disposition": map[string]int{"attached_pic": 1}},
				{
					"codec_type":          "video",
					"codec_name":          "hevc",
					"profile":             "Main 10",
					"pix_fmt":             "yuv420p10le",
					"width":               1920,
					"height":              1080,
					"sample_aspect_ratio": "1:1",
					"avg_frame_rate":      "30000/1001",
					"color_transfer":      "smpte2084",
					"color_primaries":     "bt2020",
					"color_space":         "bt2020nc",
					"nb_frames":           "375",
					"side_data_list": []map[string]any{
						{"rotation": -90},
						{"side_data_type": "DOVI configuration record"},
					},
				},
				{
					"codec_type": "audio",
					"codec_name": "aac",
					"profile":    "LC",
					"channels":   2,
					"bit_rate":   "128000",
				},
			},
		}
		jsonBytes, _ := json.Marshal(payload)

		runner := &fakeRunner{fn: func(ctx context.Context, spec CommandSpec) (CommandResult, error) {
			if spec.Name != "ffprobe" {
				t.Fatalf("expected ffprobe, got %s", spec.Name)
			}
			if !slices.Contains(spec.Env, ChildMarker) {
				t.Fatalf("worker probe missing child marker in env")
			}
			if v, _ := argVal(spec.Args, "-protocol_whitelist"); v != "file" {
				t.Fatalf("worker probe protocol_whitelist = %q", v)
			}
			return CommandResult{Stdout: jsonBytes}, nil
		}}
		tk := New(nil, WithRunner(runner), WithClock(clk))
		p, err := tk.ProbeWorkerFile(ctx, mp4Path, ProbeOptions{FileName: "vídeo-日本語.mp4"})
		if err != nil {
			t.Fatal(err)
		}
		if p.Container != ContainerMP4 || p.VCodec != "hevc" || p.Rotation != 270 || p.Width != 1080 || p.Height != 1920 {
			t.Fatalf("unexpected probe geometry/codec: %+v", p)
		}
		if !p.HDR || !p.HasDolbyVision || p.MoovAtEnd == nil || *p.MoovAtEnd {
			t.Fatalf("unexpected HDR/DOVI/moov: %+v", p)
		}
		if p.BitrateKbps == nil || *p.BitrateKbps != 1000 || p.AudioBitrateKbps == nil || *p.AudioBitrateKbps != 128 {
			t.Fatalf("unexpected bitrates: %+v", p)
		}
		if p.Frames == nil || *p.Frames != 375 {
			t.Fatalf("unexpected frames: %v", p.Frames)
		}
	})

	t.Run("error mapping preserves retryable runtime errors and caller cancellation", func(t *testing.T) {
		sample := filepath.Join(dir, "sample.bin")
		if err := os.WriteFile(sample, []byte("0123456789abcdef"), 0o600); err != nil {
			t.Fatal(err)
		}

		// Whitelist rejection -> ProbeErrUnsupported
		tkWhitelist := New(nil, WithRunner(&fakeRunner{fn: func(context.Context, CommandSpec) (CommandResult, error) {
			return CommandResult{}, &CommandError{Kind: ErrKindExit, Command: "ffprobe", ExitCode: 1, Stderr: "Format hls is not on whitelist"}
		}}))
		if _, err := tkWhitelist.ProbeWorkerFile(ctx, sample, ProbeOptions{}); !IsProbeError(err, ProbeErrUnsupported) {
			t.Fatalf("expected ProbeErrUnsupported, got %v", err)
		}

		// Timeout -> ProbeErrTimeout
		tkTimeout := New(nil, WithRunner(&fakeRunner{fn: func(context.Context, CommandSpec) (CommandResult, error) {
			return CommandResult{}, &CommandError{Kind: ErrKindTimeout, Command: "ffprobe", Timeout: time.Second}
		}}))
		if _, err := tkTimeout.ProbeWorkerFile(ctx, sample, ProbeOptions{Timeout: time.Second}); !IsProbeError(err, ProbeErrTimeout) {
			t.Fatalf("expected ProbeErrTimeout, got %v", err)
		}

		// Caller cancel -> context.Canceled (NOT ProbeError)
		cctx, cancel := context.WithCancel(ctx)
		tkCancel := New(nil, WithRunner(&fakeRunner{fn: func(context.Context, CommandSpec) (CommandResult, error) {
			cancel()
			return CommandResult{}, context.Canceled
		}}))
		if _, err := tkCancel.ProbeWorkerFile(cctx, sample, ProbeOptions{}); !errors.Is(err, context.Canceled) || IsProbeError(err, ProbeErrTimeout) {
			t.Fatalf("expected raw context.Canceled, got %v", err)
		}

		// Missing binary / EIO -> raw error (NOT ProbeError)
		tkENOENT := New(nil, WithRunner(&fakeRunner{fn: func(context.Context, CommandSpec) (CommandResult, error) {
			return CommandResult{}, &exec.Error{Name: "ffprobe", Err: exec.ErrNotFound}
		}}))
		if _, err := tkENOENT.ProbeWorkerFile(ctx, sample, ProbeOptions{}); !errors.Is(err, exec.ErrNotFound) || IsProbeError(err, ProbeErrInvalid) {
			t.Fatalf("expected raw exec.ErrNotFound, got %v", err)
		}

		tkEIO := New(nil, WithRunner(&fakeRunner{fn: func(context.Context, CommandSpec) (CommandResult, error) {
			return CommandResult{}, syscall.EIO
		}}))
		if _, err := tkEIO.ProbeWorkerFile(ctx, sample, ProbeOptions{}); !errors.Is(err, syscall.EIO) || IsProbeError(err, ProbeErrInvalid) {
			t.Fatalf("expected raw EIO, got %v", err)
		}

		// Malformed JSON -> ProbeErrInvalid
		tkBadJSON := New(nil, WithRunner(&fakeRunner{fn: func(context.Context, CommandSpec) (CommandResult, error) {
			return CommandResult{Stdout: []byte("{broken")}, nil
		}}))
		if _, err := tkBadJSON.ProbeWorkerFile(ctx, sample, ProbeOptions{}); !IsProbeError(err, ProbeErrInvalid) {
			t.Fatalf("expected ProbeErrInvalid for bad json, got %v", err)
		}

		// No playable streams -> ProbeErrInvalid
		tkEmpty := New(nil, WithRunner(&fakeRunner{fn: func(context.Context, CommandSpec) (CommandResult, error) {
			return CommandResult{Stdout: []byte(`{"format":{"format_name":"avi"},"streams":[]}`)}, nil
		}}))
		if _, err := tkEmpty.ProbeWorkerFile(ctx, sample, ProbeOptions{}); !IsProbeError(err, ProbeErrInvalid) {
			t.Fatalf("expected ProbeErrInvalid for no streams, got %v", err)
		}
	})
}

func TestVerifyVideoMetricsAllCases(t *testing.T) {
	source := Probe{
		FormatName:  MovFormat,
		Container:   ContainerMOV,
		Width:       640,
		Height:      480,
		FPS:         f64Ptr(25),
		DurationSec: f64Ptr(8),
	}
	output := source
	output.VCodec = "h264"
	output.BitrateKbps = f64Ptr(3000)

	// Phone VFR unknown source fps
	phone := source
	phone.FPS = nil
	outNoFPS := output
	outNoFPS.FPS = nil
	if err := VerifyVideoMetrics(phone, outNoFPS, VariantH264, false); err != nil {
		t.Fatalf("unexpected error for unknown phone fps: %v", err)
	}
	if err := VerifyVideoMetrics(source, outNoFPS, VariantH264, false); err == nil {
		t.Fatalf("expected frame rate error when source fps was known")
	}
	outHighFPS := output
	outHighFPS.FPS = f64Ptr(31)
	if err := VerifyVideoMetrics(phone, outHighFPS, VariantH264, false); err == nil {
		t.Fatalf("expected frame rate error for >30.5 fps")
	}

	// Priming tolerance: 150ms floor + 2% for long clips
	s1, o1 := source, output
	s1.DurationSec, o1.DurationSec = f64Ptr(1), f64Ptr(1.14)
	if err := VerifyVideoMetrics(s1, o1, VariantH264, false); err != nil {
		t.Fatalf("1.14s vs 1s should pass: %v", err)
	}
	o1.DurationSec = f64Ptr(1.16)
	if err := VerifyVideoMetrics(s1, o1, VariantH264, false); err == nil {
		t.Fatalf("1.16s vs 1s should fail")
	}
	s60, o60 := source, output
	s60.DurationSec, o60.DurationSec = f64Ptr(60), f64Ptr(61)
	if err := VerifyVideoMetrics(s60, o60, VariantH264, false); err != nil {
		t.Fatalf("61s vs 60s should pass: %v", err)
	}
	o60.DurationSec = f64Ptr(62)
	if err := VerifyVideoMetrics(s60, o60, VariantH264, false); err == nil {
		t.Fatalf("62s vs 60s should fail")
	}

	// Individual bitrate caps + audio allowance
	oCap := output
	oCap.BitrateKbps = f64Ptr(6100)
	if err := VerifyVideoMetrics(source, oCap, VariantH264, false); err != nil {
		t.Fatalf("6100 h264 should pass: %v", err)
	}
	oCap.BitrateKbps = f64Ptr(6200)
	if err := VerifyVideoMetrics(source, oCap, VariantH264, false); err == nil {
		t.Fatalf("6200 h264 should fail")
	}
	oAudio := output
	oAudio.BitrateKbps = f64Ptr(4250)
	oAudio.ACodec = "aac"
	oAudio.AudioBitrateKbps = f64Ptr(200)
	if err := VerifyVideoMetrics(source, oAudio, VariantHEVC, false); err != nil {
		t.Fatalf("hevc with 200k audio should pass: %v", err)
	}
	oAudio.ACodec = ""
	if err := VerifyVideoMetrics(source, oAudio, VariantHEVC, false); err == nil {
		t.Fatalf("hevc without audio at 4250 should fail")
	}

	// Sub-3-second 50% VBV burst
	s2, o2 := source, output
	s2.DurationSec, o2.DurationSec = f64Ptr(2), f64Ptr(2)
	o2.BitrateKbps = f64Ptr(5600)
	o2.ACodec = "aac"
	if err := VerifyVideoMetrics(s2, o2, VariantHEVC, false); err != nil {
		t.Fatalf("short hevc burst should pass: %v", err)
	}
	s3, o3 := s2, o2
	s3.DurationSec, o3.DurationSec = f64Ptr(3), f64Ptr(3)
	if err := VerifyVideoMetrics(s3, o3, VariantHEVC, false); err == nil {
		t.Fatalf("3s clip must not get 50%% burst")
	}

	// HEVC remux cap
	hevc := source
	hevc.VCodec = "hevc"
	hevc.BitrateKbps = f64Ptr(5700)
	if err := VerifyVideoMetrics(hevc, hevc, VariantHEVC, true); err != nil {
		t.Fatalf("hevc remux at 5700 should pass: %v", err)
	}
	if err := VerifyVideoMetrics(hevc, hevc, VariantHEVC, false); err == nil {
		t.Fatalf("hevc transcode at 5700 should fail")
	}
}

func TestEncodeVariantAlphaAndWebP(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	ebmlHdr := ebmlElem([]byte{0x1a, 0x45, 0xdf, 0xa3}, append([]byte{0x42, 0x86, 0x81, 0x01}, ebmlWebM...))
	cues := ebmlElem([]byte{0x1c, 0x53, 0xbb, 0x6b}, []byte{0x00, 0x01})
	cluster := ebmlElem([]byte{0x1f, 0x43, 0xb6, 0x75}, []byte{0x00, 0x01})
	validWebM := append(append([]byte(nil), ebmlHdr...), ebmlElem([]byte{0x18, 0x53, 0x80, 0x67}, append(cues, cluster...))...)

	input := filepath.Join(dir, "original.webm")
	output := filepath.Join(dir, "encoded.webm")
	if err := os.WriteFile(input, validWebM, 0o600); err != nil {
		t.Fatal(err)
	}

	source := Probe{
		FormatName:  MatroskaFormat,
		Container:   ContainerWebM,
		VCodec:      "vp9",
		Width:       640,
		Height:      480,
		FPS:         f64Ptr(25),
		DurationSec: f64Ptr(8),
		Alpha:       true,
		BitrateKbps: f64Ptr(1200),
	}

	runAlphaCase := func(outAlpha bool, sourceMin, outputMin int) (*EncodedFile, []string, error) {
		var decoded []string
		runner := &fakeRunner{fn: func(ctx context.Context, spec CommandSpec) (CommandResult, error) {
			if spec.Name == "nice" {
				if spec.OutputPath != "" {
					if err := os.WriteFile(spec.OutputPath, validWebM, 0o600); err != nil {
						return CommandResult{}, err
					}
					return CommandResult{}, nil
				}
				// Transparency probe: split line across two chunks to test streaming parser.
				inPath, _ := argVal(spec.Args, "-i")
				decoded = append(decoded, inPath)
				minVal := outputMin
				if inPath == input {
					minVal = sourceMin
				}
				line := "lavfi.signalstats.YMIN=" + string(rune('0'+minVal/100)) + string(rune('0'+(minVal/10)%10)) + string(rune('0'+minVal%10)) + "\n"
				_ = spec.OnStdout([]byte(line[:12]))
				_ = spec.OnStdout([]byte(line[12:]))
				return CommandResult{}, nil
			}
			// ffprobe on output
			pixFmt := "yuv420p"
			if outAlpha {
				pixFmt = "yuva420p"
			}
			probeJSON, _ := json.Marshal(map[string]any{
				"format": map[string]any{"format_name": MatroskaFormat, "duration": "8", "bit_rate": "1200000"},
				"streams": []map[string]any{{
					"codec_type": "video", "codec_name": "vp9", "pix_fmt": pixFmt,
					"width": 640, "height": 480, "avg_frame_rate": "25/1",
				}},
			})
			return CommandResult{Stdout: probeJSON}, nil
		}}
		tk := New(nil, WithRunner(runner))
		res, err := tk.EncodeVariant(ctx, input, output, source, Copy{Kind: VariantVP9})
		return res, decoded, err
	}

	// 1. Opaque source -> output drops alpha -> accepted, only decoded input
	res, decoded, err := runAlphaCase(false, 255, 255)
	if err != nil || res == nil || res.Alpha || !slices.Equal(decoded, []string{input}) {
		t.Fatalf("case 1: res=%+v decoded=%v err=%v", res, decoded, err)
	}
	// 2. Output has alpha plane (opaque) & source opaque -> accepted, decoded [output, input]
	res, decoded, err = runAlphaCase(true, 255, 255)
	if err != nil || res == nil || !slices.Equal(decoded, []string{output, input}) {
		t.Fatalf("case 2: res=%+v decoded=%v err=%v", res, decoded, err)
	}
	// 3. Output alpha opaque but source transparent -> rejected
	_, decoded, err = runAlphaCase(true, 128, 255)
	if err == nil || !strings.Contains(err.Error(), "lost transparency") || !slices.Equal(decoded, []string{output, input}) {
		t.Fatalf("case 3: decoded=%v err=%v", decoded, err)
	}
	// 4. Output has no alpha and source transparent -> rejected
	_, decoded, err = runAlphaCase(false, 128, 255)
	if err == nil || !strings.Contains(err.Error(), "lost transparency") || !slices.Equal(decoded, []string{input}) {
		t.Fatalf("case 4: decoded=%v err=%v", decoded, err)
	}
	// 5. Output preserves transparency -> accepted without decoding input
	res, decoded, err = runAlphaCase(true, 128, 128)
	if err != nil || res == nil || !res.Alpha || !slices.Equal(decoded, []string{output}) {
		t.Fatalf("case 5: res=%+v decoded=%v err=%v", res, decoded, err)
	}

	// WebP not smaller than input returns (nil, nil)
	inPNG := filepath.Join(dir, "tiny.png")
	outWebP := filepath.Join(dir, "tiny.webp")
	if err := os.WriteFile(inPNG, make([]byte, 50), 0o600); err != nil {
		t.Fatal(err)
	}
	tkLarger := New(nil, WithRunner(&fakeRunner{fn: func(ctx context.Context, spec CommandSpec) (CommandResult, error) {
		return CommandResult{}, os.WriteFile(spec.OutputPath, make([]byte, 60), 0o600)
	}}))
	discarded, err := tkLarger.EncodeVariant(ctx, inPNG, outWebP, Probe{
		FormatName: "png_pipe", Container: ContainerImage, VCodec: "png", Width: 100, Height: 100,
	}, Copy{Kind: VariantWebP})
	if err != nil || discarded != nil {
		t.Fatalf("expected (nil, nil) for larger WebP, got (%+v, %v)", discarded, err)
	}

	// Animated WebP output smaller than input patches ANMF frame durations in place.
	inAnim := filepath.Join(dir, "in-anim.png")
	outAnim := filepath.Join(dir, "out-anim.webp")
	if err := os.WriteFile(inAnim, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	tkAnimWebP := New(nil, WithRunner(&fakeRunner{fn: func(ctx context.Context, spec CommandSpec) (CommandResult, error) {
		if spec.Name != "nice" {
			t.Fatalf("animated WebP probe should short-circuit ffprobe, got %s", spec.Name)
		}
		return CommandResult{}, os.WriteFile(spec.OutputPath, buildWebP(120, 80, true, true, []int{33, 33, 0}), 0o600)
	}}))
	encodedAnim, err := tkAnimWebP.EncodeVariant(ctx, inAnim, outAnim, Probe{
		FormatName:       "apng",
		Container:        ContainerAPNG,
		VCodec:           "apng",
		Width:            120,
		Height:           80,
		Alpha:            true,
		Animated:         true,
		Frames:           iPtr(3),
		FrameDurationsMs: []float64{1000.0 / 30.0, 1000.0 / 30.0, 1000.0 / 30.0},
	}, Copy{Kind: VariantWebP})
	if err != nil || encodedAnim == nil || encodedAnim.Width != 120 || encodedAnim.Height != 80 || !encodedAnim.Alpha {
		t.Fatalf("unexpected animated webp result: %+v err=%v", encodedAnim, err)
	}
	patched, err := ReadMediaHeaders(ctx, outAnim)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(patched.FrameDurationsMs, []float64{33, 34, 33}) {
		t.Fatalf("expected patched durations [33 34 33], got %v", patched.FrameDurationsMs)
	}

	// Output exceeding RunFFmpeg MaxOutputBytes fails cleanly.
	outBig := filepath.Join(dir, "oversized.bin")
	tkCap := New(nil, WithRunner(&fakeRunner{fn: func(ctx context.Context, spec CommandSpec) (CommandResult, error) {
		return CommandResult{}, os.WriteFile(spec.OutputPath, make([]byte, 128), 0o600)
	}}))
	if err := tkCap.RunFFmpeg(ctx, []string{"-f", "null", outBig}, FFmpegOptions{OutputPath: outBig, MaxOutputBytes: 64}); !errors.Is(err, ErrOutputLimit) {
		t.Fatalf("expected ErrOutputLimit, got %v", err)
	}
}

func TestVODClipHelpers(t *testing.T) {
	ctx := context.Background()

	// Env timeout parsing
	vars := core.MapVars{
		"CLIP_RECOMMENDATION_DOWNLOAD_TIMEOUT_MS": "1000", // below 60s floor -> 60s
		"CLIP_RECOMMENDATION_FFMPEG_TIMEOUT_MS":   "120000",
	}
	if got := VODDownloadTimeout(vars); got != 60*time.Second {
		t.Fatalf("VODDownloadTimeout floor = %v, want 60s", got)
	}
	if got := VODCommandTimeout(vars); got != 120*time.Second {
		t.Fatalf("VODCommandTimeout = %v, want 120s", got)
	}
	if got := VODDownloadTimeout(nil); got != DefaultVODDownloadTimeout {
		t.Fatalf("default download timeout = %v", got)
	}

	// Argument injection guard on vodURL
	if _, err := VODDownloadArgs("--exec=evil", "/tmp/vod.mp4"); err == nil {
		t.Fatalf("expected error for leading dash vodURL")
	}

	// DownloadVOD masks exit stderr with safe user-facing message
	tkFailDL := New(nil, WithRunner(&fakeRunner{fn: func(ctx context.Context, spec CommandSpec) (CommandResult, error) {
		if spec.Name != "yt-dlp" || !slices.Equal(spec.Args, []string{"--no-progress", "-S", "res:720", "-o", "/tmp/vod.mp4", "https://www.twitch.tv/videos/123"}) {
			t.Fatalf("unexpected yt-dlp spec: %+v", spec)
		}
		return CommandResult{}, &CommandError{Kind: ErrKindExit, Command: "yt-dlp", ExitCode: 1, Stderr: "secret token leak"}
	}}))
	if err := tkFailDL.DownloadVOD(ctx, "https://www.twitch.tv/videos/123", "/tmp/vod.mp4", 0); !errors.Is(err, ErrVODDownloadFailed) {
		t.Fatalf("expected ErrVODDownloadFailed, got %v", err)
	}

	// ParseMediaDuration edge cases
	if d, err := ParseMediaDuration("  42.25\n"); err != nil || d != 42.25 {
		t.Fatalf("ParseMediaDuration valid = %v, %v", d, err)
	}
	for _, bad := range []string{"", "N/A", "0", "-5", "NaN", "Inf"} {
		if _, err := ParseMediaDuration(bad); !errors.Is(err, ErrInvalidDuration) {
			t.Fatalf("ParseMediaDuration(%q) = %v, want ErrInvalidDuration", bad, err)
		}
	}

	// CutVideoSegment checks duration tolerance (0.5s)
	cutRunner := &fakeRunner{fn: func(ctx context.Context, spec CommandSpec) (CommandResult, error) {
		if spec.Name == "ffprobe" {
			return CommandResult{Stdout: []byte("29.7\n")}, nil
		}
		return CommandResult{}, nil
	}}
	tkCut := New(nil, WithRunner(cutRunner))
	if err := tkCut.CutVideoSegment(ctx, "/tmp/vod.mp4", "/tmp/preview.mp4", 10, 40, 2*time.Minute); err != nil {
		t.Fatalf("expected cut within 0.5s tolerance to pass, got %v", err)
	}
	if len(cutRunner.calls) != 2 || cutRunner.calls[0].Name != "ffmpeg" || cutRunner.calls[1].Name != "ffprobe" {
		t.Fatalf("unexpected cut calls: %+v", cutRunner.calls)
	}

	// CutVideoSegment mismatch (>0.5s)
	tkMismatch := New(nil, WithRunner(&fakeRunner{fn: func(ctx context.Context, spec CommandSpec) (CommandResult, error) {
		if spec.Name == "ffprobe" {
			return CommandResult{Stdout: []byte("25.0\n")}, nil
		}
		return CommandResult{}, nil
	}}))
	if err := tkMismatch.CutVideoSegment(ctx, "/tmp/vod.mp4", "/tmp/preview.mp4", 10, 40, 2*time.Minute); !errors.Is(err, ErrClipDurationMismatch) {
		t.Fatalf("expected ErrClipDurationMismatch, got %v", err)
	}

	// RenderReviewWindow verifies clock drawtext filter and bounds rejection
	rvArgs, err := RenderReviewWindowArgs("/tmp/vod.mp4", "/tmp/review.mp4", 12.5, 60)
	if err != nil {
		t.Fatal(err)
	}
	if vf, _ := argVal(rvArgs, "-vf"); !strings.Contains(vf, ClipClockFontPath) || !strings.Contains(vf, "fps=3") {
		t.Fatalf("unexpected review vf: %q", vf)
	}
	if _, err := SourceRangeArgs("/tmp/vod.mp4", -1, 10); err == nil {
		t.Fatalf("expected error for negative startSec")
	}
	if _, err := CutVideoSegmentArgs("/tmp/vod.mp4", "/tmp/out.mp4", 30, 30); err == nil {
		t.Fatalf("expected error for endSec <= startSec")
	}
}
