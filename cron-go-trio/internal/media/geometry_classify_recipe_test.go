package media

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func f64Ptr(v float64) *float64 { return &v }
func iPtr(v int) *int           { return &v }
func bPtr(v bool) *bool         { return &v }

func TestGeometry(t *testing.T) {
	sizeCases := []struct {
		w, h  float64
		image bool
		wantW int
		wantH int
	}{
		{1440, 1440, false, 1080, 1080},
		{1600, 1200, false, 1440, 1080},
		{2160, 3840, false, 1080, 1920},
		{3840, 2160, false, 1920, 1080},
		{853, 479, false, 852, 478},
		{100, 90, false, 100, 90},
		{1080, 1920, true, 607, 1080},
		{853, 479, true, 853, 479},
		{0, 100, false, 0, 0},
		{math.NaN(), 100, false, 0, 0},
	}
	for _, tc := range sizeCases {
		w, h := TargetSize(tc.w, tc.h, tc.image)
		if w != tc.wantW || h != tc.wantH {
			t.Errorf("TargetSize(%v,%v,%v) = (%d,%d), want (%d,%d)", tc.w, tc.h, tc.image, w, h, tc.wantW, tc.wantH)
		}
	}

	if fps, ok := AverageFPS("30000/1001", "600/1"); !ok || math.Abs(fps-30000.0/1001.0) > 1e-9 {
		t.Errorf("AverageFPS(30000/1001, 600/1) = %v, %v", fps, ok)
	}
	if _, ok := AverageFPS("0/0", "600/1"); ok {
		t.Errorf("AverageFPS(0/0, 600/1) should be unknown")
	}
	if fps, ok := AverageFPS("0/0", "120/1"); !ok || fps != 120 {
		t.Errorf("AverageFPS(0/0, 120/1) = %v, %v", fps, ok)
	}
	if _, ok := AverageFPS("0/1", "30/1"); ok {
		t.Errorf("AverageFPS(0/1, 30/1) should be unknown")
	}

	for _, fps := range []float64{49, 50, 51} {
		if got, ok := TargetFPS(f64Ptr(fps)); !ok || got != 25 {
			t.Errorf("TargetFPS(%v) = (%d,%v), want (25,true)", fps, got, ok)
		}
	}
	for _, fps := range []float64{30.51, 48, 52, 60} {
		if got, ok := TargetFPS(f64Ptr(fps)); !ok || got != 30 {
			t.Errorf("TargetFPS(%v) = (%d,%v), want (30,true)", fps, got, ok)
		}
	}
	for _, fps := range []*float64{nil, f64Ptr(25), f64Ptr(30), f64Ptr(30.5)} {
		if _, ok := TargetFPS(fps); ok {
			t.Errorf("TargetFPS(%v) should pass through", fps)
		}
	}

	dw, dh := DisplaySize(720, 576, "16:15", 0)
	if math.Abs(dw-768) > 1e-6 || dh != 576 {
		t.Errorf("DisplaySize anamorphic = (%v,%v), want (768,576)", dw, dh)
	}
	rw, rh := DisplaySize(640, 480, "1:1", 90)
	if rw != 480 || rh != 640 {
		t.Errorf("DisplaySize rotated = (%v,%v), want (480,640)", rw, rh)
	}
}

func formatCopies(p Plan) []string {
	out := make([]string, len(p.Copies))
	for i, c := range p.Copies {
		if c.Remux {
			out[i] = string(c.Kind) + ":remux"
		} else {
			out[i] = string(c.Kind)
		}
	}
	return out
}

func TestClassifyMediaAllCases(t *testing.T) {
	video := AssetInfo{MediaType: MediaTypeVideo, MIMEType: "video/mp4"}
	base := Probe{
		FormatName:  MovFormat,
		Container:   ContainerMP4,
		VCodec:      "h264",
		VProfile:    "High",
		PixFmt:      "yuv420p",
		Width:       1920,
		Height:      1080,
		FPS:         f64Ptr(30),
		BitrateKbps: f64Ptr(6000),
		DurationSec: f64Ptr(10),
		MoovAtEnd:   bPtr(false),
		ProbedAt:    time.Unix(1700000000, 0).UTC(),
	}

	cases := []struct {
		name   string
		mutate func(*Probe)
		want   []string
	}{
		{"H264 MP4 fast start within limits", func(p *Probe) {}, []string{}},
		{"H264 MOV", func(p *Probe) { p.Container = ContainerMOV }, []string{"h264:remux"}},
		{"H264 MP4 index at end", func(p *Probe) { p.MoovAtEnd = bPtr(true) }, []string{"h264:remux"}},
		{"H264 unknown index layout", func(p *Probe) { p.MoovAtEnd = nil }, []string{"h264:remux"}},
		{"H264 baseline and compliant AAC", func(p *Probe) {
			p.VProfile = "Constrained Baseline"
			p.ACodec = "aac"
			p.AProfile = "LC"
			p.AChannels = 2
		}, []string{}},
		{"H264 non-AAC audio", func(p *Probe) { p.ACodec = "dts" }, []string{"h264"}},
		{"H264 multichannel AAC", func(p *Probe) { p.ACodec = "aac"; p.AProfile = "LC"; p.AChannels = 6 }, []string{"h264"}},
		{"H264 HE-AAC", func(p *Probe) { p.ACodec = "aac"; p.AProfile = "HE-AAC"; p.AChannels = 2 }, []string{"h264"}},
		{"H264 10-bit", func(p *Probe) { p.PixFmt = "yuv420p10le" }, []string{"h264"}},
		{"H264 4:2:2", func(p *Probe) { p.PixFmt = "yuv422p" }, []string{"h264"}},
		{"H264 HDR", func(p *Probe) { p.HDR = true }, []string{"h264"}},
		{"H264 Matroska", func(p *Probe) { p.Container = ContainerMatroska }, []string{"h264"}},
		{"HEVC faststart", func(p *Probe) { p.VCodec = "hevc" }, []string{"h264"}},
		{"HEVC index at end", func(p *Probe) { p.VCodec = "hevc"; p.MoovAtEnd = bPtr(true) }, []string{"hevc:remux", "h264"}},
		{"HEVC Matroska", func(p *Probe) { p.VCodec = "hevc"; p.Container = ContainerMatroska }, []string{"hevc:remux", "h264"}},
		{"HEVC 10-bit", func(p *Probe) { p.VCodec = "hevc"; p.PixFmt = "yuv420p10le" }, []string{"hevc", "h264"}},
		{"HEVC HLG", func(p *Probe) { p.VCodec = "hevc"; p.HDR = true }, []string{"hevc", "h264"}},
		{"HEVC Dolby Vision", func(p *Probe) { p.VCodec = "hevc"; p.HasDolbyVision = true }, []string{"hevc", "h264"}},
		{"VP8 WebM", func(p *Probe) { p.VCodec = "vp8"; p.Container = ContainerWebM }, []string{}},
		{"VP9 WebM", func(p *Probe) { p.VCodec = "vp9"; p.Container = ContainerWebM }, []string{}},
		{"VP9 WebM 10-bit", func(p *Probe) { p.VCodec = "vp9"; p.Container = ContainerWebM; p.PixFmt = "yuv420p10le" }, []string{"h264"}},
		{"AV1 within limits", func(p *Probe) { p.VCodec = "av1" }, []string{"h264"}},
		{"Video too wide", func(p *Probe) { p.Width = 1921 }, []string{"vp9", "hevc", "h264"}},
		{"Square video exceeds short side", func(p *Probe) { p.Width = 1440; p.Height = 1440 }, []string{"vp9", "hevc", "h264"}},
		{"Portrait video within orientation-aware bounds", func(p *Probe) { p.Width = 1080; p.Height = 1920 }, []string{}},
		{"Video above fps threshold", func(p *Probe) { p.FPS = f64Ptr(30.51) }, []string{"vp9", "hevc", "h264"}},
		{"Video inside fps threshold", func(p *Probe) { p.FPS = f64Ptr(30.5) }, []string{}},
		{"Video exceeds bitrate", func(p *Probe) { p.BitrateKbps = f64Ptr(6001) }, []string{"vp9", "hevc", "h264"}},
		{"VP9 alpha above fps", func(p *Probe) { p.VCodec = "vp9"; p.Container = ContainerWebM; p.Alpha = true; p.FPS = f64Ptr(60) }, []string{"vp9"}},
		{"VP8 alpha within limits", func(p *Probe) { p.VCodec = "vp8"; p.Container = ContainerWebM; p.Alpha = true }, []string{}},
		{"VP9 alpha within limits", func(p *Probe) { p.VCodec = "vp9"; p.Container = ContainerWebM; p.Alpha = true }, []string{}},
		{"ProRes alpha needs VP9", func(p *Probe) { p.VCodec = "prores"; p.Container = ContainerMOV; p.Alpha = true }, []string{"vp9"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := base
			tc.mutate(&p)
			plan := ClassifyMedia(p, video)
			wantStatus := StatusSkipped
			if len(tc.want) > 0 {
				wantStatus = StatusPending
			}
			if plan.Status != wantStatus {
				t.Fatalf("status = %s, want %s", plan.Status, wantStatus)
			}
			if got := formatCopies(plan); !slices.Equal(got, tc.want) {
				t.Fatalf("copies = %v, want %v", got, tc.want)
			}
		})
	}

	// Image codecs
	for _, vc := range []string{"gif", "png", "apng", "mjpeg", "bmp", "tiff", "webp"} {
		p := base
		p.VCodec = vc
		p.Container = ContainerImage
		p.Animated = vc == "gif" || vc == "apng"
		if p.Animated {
			p.FrameDurationsMs = []float64{200, 300}
		}
		plan := ClassifyMedia(p, AssetInfo{MediaType: MediaTypeImage, MIMEType: "image/png"})
		if !slices.Equal(formatCopies(plan), []string{"webp"}) {
			t.Fatalf("%s image copies = %v, want [webp]", vc, formatCopies(plan))
		}
	}

	// Terminal classifications
	animWebp := base
	animWebp.VCodec = "webp"
	animWebp.Container = ContainerImage
	animWebp.Animated = true
	if got := formatCopies(ClassifyMedia(animWebp, video)); len(got) != 0 {
		t.Fatalf("animated webp should skip, got %v", got)
	}
	if plan := ClassifyMedia(base, AssetInfo{MediaType: MediaTypeImage, MIMEType: "image/svg+xml"}); !slices.Equal(plan.Reasons, []OptimizeReason{ReasonUnsupported}) {
		t.Fatalf("svg reasons = %v", plan.Reasons)
	}
	if plan := ClassifyMedia(base, AssetInfo{MediaType: MediaTypeAudio, MIMEType: "audio/mpeg"}); !slices.Equal(plan.Reasons, []OptimizeReason{ReasonAudio}) {
		t.Fatalf("audio reasons = %v", plan.Reasons)
	}
	audioOnly := base
	audioOnly.VCodec = ""
	audioOnly.ACodec = "aac"
	if plan := ClassifyMedia(audioOnly, video); !slices.Equal(plan.Reasons, []OptimizeReason{ReasonAudio}) {
		t.Fatalf("audio-only reasons = %v", plan.Reasons)
	}
	animNoDurs := base
	animNoDurs.Container = ContainerGIF
	animNoDurs.VCodec = "gif"
	animNoDurs.Animated = true
	animNoDurs.Frames = iPtr(2)
	if plan := ClassifyMedia(animNoDurs, video); !slices.Equal(plan.Reasons, []OptimizeReason{ReasonUnsupported}) {
		t.Fatalf("animated without durations reasons = %v", plan.Reasons)
	}

	tooLargeMutators := []func(*Probe){
		func(p *Probe) { p.Width = 3841 },
		func(p *Probe) { p.Width = 3840; p.Height = 2161 },
		func(p *Probe) { p.CodedWidth = 3841 },
		func(p *Probe) { p.DurationSec = f64Ptr(601) },
		func(p *Probe) { p.Container = ContainerImage; p.Width = 8193 },
		func(p *Probe) { p.Container = ContainerImage; p.Frames = iPtr(1001) },
		func(p *Probe) { p.Container = ContainerGIF; p.Animated = true; p.Frames = iPtr(200) },
	}
	for i, m := range tooLargeMutators {
		p := base
		m(&p)
		if plan := ClassifyMedia(p, video); !slices.Equal(plan.Reasons, []OptimizeReason{ReasonTooLarge}) {
			t.Fatalf("tooLarge[%d] reasons = %v", i, plan.Reasons)
		}
	}
}

func argVal(args []string, flag string) (string, bool) {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1], true
		}
	}
	return "", false
}

func TestEncodeArgsAndVariantKey(t *testing.T) {
	base := Probe{
		FormatName: MovFormat,
		Container:  ContainerMP4,
		VCodec:     "h264",
		ACodec:     "aac",
		AProfile:   "LC",
		AChannels:  2,
		Width:      853,
		Height:     480,
		FPS:        f64Ptr(50),
		ProbedAt:   time.Unix(1700000000, 0).UTC(),
	}

	h264, err := EncodeArgs("in.mp4", "out.mp4", base, Copy{Kind: VariantH264})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := argVal(h264, "-protocol_whitelist"); v != "file,pipe" {
		t.Fatalf("protocol_whitelist = %q", v)
	}
	if v, _ := argVal(h264, "-enable_drefs"); v != "0" {
		t.Fatalf("enable_drefs = %q", v)
	}
	if slices.Index(h264, "-threads") >= slices.Index(h264, "-i") {
		t.Fatalf("-threads must precede -i")
	}
	if v, _ := argVal(h264, "-threads:v"); v != "6" {
		t.Fatalf("-threads:v = %q", v)
	}
	if v, _ := argVal(h264, "-c:v"); v != "libx264" {
		t.Fatalf("-c:v = %q", v)
	}
	if v, _ := argVal(h264, "-c:a"); v != "copy" {
		t.Fatalf("-c:a = %q", v)
	}
	if v, _ := argVal(h264, "-vf"); v != "scale=852:480,setsar=1,fps=25" {
		t.Fatalf("-vf = %q", v)
	}
	if v, _ := argVal(h264, "-fps_mode"); v != "cfr" {
		t.Fatalf("-fps_mode = %q", v)
	}
	if v, _ := argVal(h264, "-metadata"); v != EncodeMarker {
		t.Fatalf("-metadata = %q", v)
	}

	// HEVC with HDR and HE-AAC
	hdrProbe := base
	hdrProbe.FPS = f64Ptr(22)
	hdrProbe.AProfile = "HE-AAC"
	hdrProbe.HDR = true
	hdrProbe.ColorTransfer = "arib-std-b67"
	hevc, err := EncodeArgs("in.mp4", "out.mp4", hdrProbe, Copy{Kind: VariantHEVC})
	if err != nil {
		t.Fatal(err)
	}
	vf, _ := argVal(hevc, "-vf")
	if !strings.Contains(vf, "zscale=t=linear:npl=100:pin=bt2020:min=bt2020nc:tin=arib-std-b67") ||
		!strings.Contains(vf, "tonemap=hable:desat=0") ||
		!strings.Contains(vf, "format=yuv444p") ||
		!strings.Contains(vf, "sidedata=mode=delete:type=DOVI_METADATA") {
		t.Fatalf("unexpected HDR vf: %s", vf)
	}
	if v, _ := argVal(hevc, "-tag:v"); v != "hvc1" {
		t.Fatalf("-tag:v = %q", v)
	}
	if v, _ := argVal(hevc, "-c:a"); v != "aac" {
		t.Fatalf("-c:a = %q", v)
	}
	if v, _ := argVal(hevc, "-fps_mode"); v != "passthrough" {
		t.Fatalf("-fps_mode = %q", v)
	}

	// VP9 HDR + Alpha filter_complex
	hdrAlpha := base
	hdrAlpha.VCodec = "vp9"
	hdrAlpha.Alpha = true
	hdrAlpha.HDR = true
	hdrAlpha.ColorTransfer = "smpte2084"
	vp9, err := EncodeArgs("in.mov", "out.webm", hdrAlpha, Copy{Kind: VariantVP9})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := argVal(vp9[:slices.Index(vp9, "-i")], "-c:v"); v != "libvpx-vp9" {
		t.Fatalf("input decoder = %q", v)
	}
	if fc, ok := argVal(vp9, "-filter_complex"); !ok || !strings.Contains(fc, "alphaextract[alpha]") || !strings.Contains(fc, "alphamerge") {
		t.Fatalf("unexpected filter_complex: %q", fc)
	}
	if v, _ := argVal(vp9, "-pix_fmt"); v != "yuva420p" {
		t.Fatalf("-pix_fmt = %q", v)
	}
	if v, _ := argVal(vp9, "-auto-alt-ref"); v != "0" {
		t.Fatalf("-auto-alt-ref = %q", v)
	}
	if v, _ := argVal(vp9, "-cues_to_front"); v != "1" {
		t.Fatalf("-cues_to_front = %q", v)
	}
	if v, _ := argVal(vp9, "-c:a"); v != "libopus" {
		t.Fatalf("-c:a = %q", v)
	}

	// Animated GIF -> WebP
	gifProbe := base
	gifProbe.Container = ContainerGIF
	gifProbe.Animated = true
	webpAnim, err := EncodeArgs("in.gif", "out.webp", gifProbe, Copy{Kind: VariantWebP})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := argVal(webpAnim, "-min_delay"); v != "0" {
		t.Fatalf("gif -min_delay = %q", v)
	}
	if v, _ := argVal(webpAnim, "-c:v"); v != "libwebp_anim" {
		t.Fatalf("webp -c:v = %q", v)
	}
	if _, ok := argVal(webpAnim, "-frames:v"); ok {
		t.Fatalf("animated webp must not set -frames:v")
	}

	// Narrow 1x1 video rejected (rounds to 0x0 for 4:2:0)
	narrow := base
	narrow.Width = 1
	narrow.Height = 1
	if _, err := EncodeArgs("in.mp4", "out.mp4", narrow, Copy{Kind: VariantH264}); err == nil {
		t.Fatalf("expected error for 1x1 video")
	}

	// Timeout bounds
	if EncodeTimeout(nil).Milliseconds() != 120_000 {
		t.Fatalf("nil timeout = %v", EncodeTimeout(nil))
	}
	if EncodeTimeout(f64Ptr(40)).Milliseconds() != 320_000 {
		t.Fatalf("40s timeout = %v", EncodeTimeout(f64Ptr(40)))
	}
	if EncodeTimeout(f64Ptr(600)).Milliseconds() != 1_200_000 {
		t.Fatalf("600s timeout = %v", EncodeTimeout(f64Ptr(600)))
	}

	// VariantKey with nested UTF-8 path and root path
	k1, err := VariantKey("uploads/canales/café-日本語/clip.mp4", VariantVP9)
	if err != nil || !strings.HasPrefix(k1, "uploads/canales/café-日本語/opt/") || !strings.HasSuffix(k1, "-vp9.webm") {
		t.Fatalf("unexpected VariantKey: %q err=%v", k1, err)
	}
	k2, err := VariantKey("root.mp4", VariantH264)
	if err != nil || !strings.HasPrefix(k2, "opt/") || !strings.HasSuffix(k2, "-h264.mp4") {
		t.Fatalf("unexpected root VariantKey: %q err=%v", k2, err)
	}
	if _, err := VariantKey("root.mp4", VariantKind("bogus")); err == nil {
		t.Fatalf("expected error for invalid variant kind")
	}
}
