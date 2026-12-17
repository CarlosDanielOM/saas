package media

import (
	"reflect"
	"testing"
)

func classifyBaseProbe() *Probe {
	return &Probe{
		FormatName:  MOVFormat,
		Container:   "mp4",
		VCodec:      "h264",
		VProfile:    "High",
		PixFmt:      "yuv420p",
		Width:       ptrFloat(1920),
		Height:      ptrFloat(1080),
		FPS:         ptrFloat(30),
		BitrateKbps: ptrFloat(6000),
		DurationSec: ptrFloat(10),
		MoovAtEnd:   ptrBool(false),
	}
}

func planCopies(plan MediaOptimizePlan) []string {
	out := make([]string, 0, len(plan.Copies))
	for _, copy := range plan.Copies {
		label := string(copy.Kind)
		if copy.Remux {
			label += ":remux"
		}
		out = append(out, label)
	}
	return out
}

func TestClassifyMediaVideoCases(t *testing.T) {
	video := AssetInfo{MimeType: "video/mp4", MediaType: "video"}
	cases := []struct {
		name     string
		override func(*Probe)
		want     []string
	}{
		{"H264 MP4 fast start within the limits", nil, []string{}},
		{"H264 MOV or index at end", func(p *Probe) { p.Container = "mov" }, []string{"h264:remux"}},
		{"H264 MP4 index at end", func(p *Probe) { p.MoovAtEnd = ptrBool(true) }, []string{"h264:remux"}},
		{"H264 with unknown index layout", func(p *Probe) { p.MoovAtEnd = nil }, []string{"h264:remux"}},
		{"H264 baseline and compliant AAC", func(p *Probe) {
			p.VProfile = "Constrained Baseline"
			p.ACodec = "aac"
			p.AProfile = "LC"
			p.AChannels = ptrInt(2)
		}, []string{}},
		{"H264 with non-AAC audio", func(p *Probe) {
			p.ACodec = "dts"
		}, []string{"h264"}},
		{"H264 with multichannel AAC", func(p *Probe) {
			p.ACodec = "aac"
			p.AProfile = "LC"
			p.AChannels = ptrInt(6)
		}, []string{"h264"}},
		{"H264 with AAC-HE", func(p *Probe) {
			p.ACodec = "aac"
			p.AProfile = "HE-AAC"
			p.AChannels = ptrInt(2)
		}, []string{"h264"}},
		{"H264 10-bit", func(p *Probe) { p.PixFmt = "yuv420p10le" }, []string{"h264"}},
		{"H264 4:2:2", func(p *Probe) { p.PixFmt = "yuv422p" }, []string{"h264"}},
		{"H264 HDR", func(p *Probe) { p.HDR = true }, []string{"h264"}},
		{"H264 in Matroska", func(p *Probe) { p.Container = "matroska" }, []string{"h264"}},
		{"HEVC faststart", func(p *Probe) { p.VCodec = "hevc" }, []string{"h264"}},
		{"HEVC index at end", func(p *Probe) {
			p.VCodec = "hevc"
			p.MoovAtEnd = ptrBool(true)
		}, []string{"hevc:remux", "h264"}},
		{"HEVC in Matroska", func(p *Probe) {
			p.VCodec = "hevc"
			p.Container = "matroska"
		}, []string{"hevc:remux", "h264"}},
		{"HEVC 10-bit", func(p *Probe) {
			p.VCodec = "hevc"
			p.PixFmt = "yuv420p10le"
		}, []string{"hevc", "h264"}},
		{"HEVC HLG", func(p *Probe) {
			p.VCodec = "hevc"
			p.HDR = true
		}, []string{"hevc", "h264"}},
		{"HEVC Dolby Vision configuration", func(p *Probe) {
			p.VCodec = "hevc"
			p.HasDolbyVision = true
		}, []string{"hevc", "h264"}},
		{"VP8 WebM", func(p *Probe) {
			p.VCodec = "vp8"
			p.Container = "webm"
		}, []string{}},
		{"VP9 WebM", func(p *Probe) {
			p.VCodec = "vp9"
			p.Container = "webm"
		}, []string{}},
		{"VP9 WebM 10-bit", func(p *Probe) {
			p.VCodec = "vp9"
			p.Container = "webm"
			p.PixFmt = "yuv420p10le"
		}, []string{"h264"}},
		{"AV1 within limits", func(p *Probe) { p.VCodec = "av1" }, []string{"h264"}},
		{"Video too wide", func(p *Probe) { p.Width = ptrFloat(1921) }, []string{"vp9", "hevc", "h264"}},
		{"Square video exceeds the shorter side", func(p *Probe) {
			p.Width = ptrFloat(1440)
			p.Height = ptrFloat(1440)
		}, []string{"vp9", "hevc", "h264"}},
		{"Portrait video is inside the orientation-aware bounds", func(p *Probe) {
			p.Width = ptrFloat(1080)
			p.Height = ptrFloat(1920)
		}, []string{}},
		{"Video above the fps threshold", func(p *Probe) { p.FPS = ptrFloat(30.51) }, []string{"vp9", "hevc", "h264"}},
		{"Video inside the fps threshold", func(p *Probe) { p.FPS = ptrFloat(30.5) }, []string{}},
		{"Video exceeds overall bitrate", func(p *Probe) { p.BitrateKbps = ptrFloat(6001) }, []string{"vp9", "hevc", "h264"}},
		{"VP9 alpha above fps limit", func(p *Probe) {
			p.VCodec = "vp9"
			p.Container = "webm"
			p.Alpha = true
			p.FPS = ptrFloat(60)
		}, []string{"vp9"}},
		{"VP8 alpha is within limits", func(p *Probe) {
			p.VCodec = "vp8"
			p.Container = "webm"
			p.Alpha = true
		}, []string{}},
		{"VP9 alpha is within limits", func(p *Probe) {
			p.VCodec = "vp9"
			p.Container = "webm"
			p.Alpha = true
		}, []string{}},
		{"ProRes alpha needs VP9", func(p *Probe) {
			p.VCodec = "prores"
			p.Container = "mov"
			p.Alpha = true
		}, []string{"vp9"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			probe := classifyBaseProbe()
			if test.override != nil {
				test.override(probe)
			}
			plan := ClassifyMedia(probe, video)
			wantStatus := "skipped"
			if len(test.want) > 0 {
				wantStatus = "pending"
			}
			if plan.Status != wantStatus {
				t.Fatalf("status = %q; want %q", plan.Status, wantStatus)
			}
			if got := planCopies(plan); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("copies = %v; want %v", got, test.want)
			}
		})
	}
}

func TestClassifyMediaImageCases(t *testing.T) {
	for _, vcodec := range []string{"gif", "png", "apng", "mjpeg", "bmp", "tiff", "webp"} {
		t.Run(vcodec, func(t *testing.T) {
			probe := classifyBaseProbe()
			probe.VCodec = vcodec
			probe.Container = "image"
			animated := vcodec == "gif" || vcodec == "apng"
			probe.Animated = animated
			if animated {
				probe.FrameDurationsMs = []float64{200, 300}
			}
			plan := ClassifyMedia(probe, AssetInfo{MimeType: "image/png", MediaType: "image"})
			if !reflect.DeepEqual(planCopies(plan), []string{"webp"}) {
				t.Fatalf("copies = %v", planCopies(plan))
			}
			if len(plan.Reasons) != 1 || plan.Reasons[0] != ReasonImage {
				t.Fatalf("reasons = %v", plan.Reasons)
			}
		})
	}
}

func TestClassifyMediaTerminalCases(t *testing.T) {
	video := AssetInfo{MimeType: "video/mp4", MediaType: "video"}
	base := classifyBaseProbe()

	animatedWebp := classifyBaseProbe()
	animatedWebp.VCodec = "webp"
	animatedWebp.Container = "image"
	animatedWebp.Animated = true
	if got := planCopies(ClassifyMedia(animatedWebp, video)); len(got) != 0 {
		t.Fatalf("animated WebP copies = %v", got)
	}

	svg := ClassifyMedia(base, AssetInfo{MimeType: "image/svg+xml", MediaType: "image"})
	if !reflect.DeepEqual(svg.Reasons, []MediaOptimizeReason{ReasonUnsupported}) {
		t.Fatalf("SVG reasons = %v", svg.Reasons)
	}
	audio := ClassifyMedia(base, AssetInfo{MimeType: "audio/mpeg", MediaType: "audio"})
	if !reflect.DeepEqual(audio.Reasons, []MediaOptimizeReason{ReasonAudio}) {
		t.Fatalf("audio reasons = %v", audio.Reasons)
	}
	audioOnly := classifyBaseProbe()
	audioOnly.VCodec = ""
	audioOnly.ACodec = "aac"
	if got := ClassifyMedia(audioOnly, video).Reasons; !reflect.DeepEqual(got, []MediaOptimizeReason{ReasonAudio}) {
		t.Fatalf("audio-only probe reasons = %v", got)
	}
	largeCases := []func(*Probe){
		func(p *Probe) { p.Width = ptrFloat(3841) },
		func(p *Probe) { p.Width = ptrFloat(3840); p.Height = ptrFloat(2161) },
		func(p *Probe) { p.CodedWidth = ptrFloat(3841) },
		func(p *Probe) { p.DurationSec = ptrFloat(601) },
		func(p *Probe) { p.Container = "image"; p.Width = ptrFloat(8193) },
		func(p *Probe) { p.Container = "image"; p.Frames = ptrInt(1001) },
		func(p *Probe) {
			p.Container = "gif"
			p.Animated = true
			p.Frames = ptrInt(200)
		},
	}
	for index, mutate := range largeCases {
		probe := classifyBaseProbe()
		mutate(probe)
		reasons := ClassifyMedia(probe, video).Reasons
		if !reflect.DeepEqual(reasons, []MediaOptimizeReason{ReasonTooLarge}) {
			t.Fatalf("large case %d reasons = %v", index, reasons)
		}
	}
}

func TestClassifyMediaHEVCReasonCombinations(t *testing.T) {
	video := AssetInfo{MimeType: "video/mp4", MediaType: "video"}
	indexed := classifyBaseProbe()
	indexed.VCodec = "hevc"
	indexed.MoovAtEnd = ptrBool(true)
	plan := ClassifyMedia(indexed, video)
	if !reflect.DeepEqual(plan.Reasons, []MediaOptimizeReason{ReasonCodec, ReasonIndex}) {
		t.Fatalf("HEVC index-at-end reasons = %v", plan.Reasons)
	}
	matroska := classifyBaseProbe()
	matroska.VCodec = "hevc"
	matroska.Container = "matroska"
	plan = ClassifyMedia(matroska, video)
	if !reflect.DeepEqual(plan.Reasons, []MediaOptimizeReason{ReasonCodec, ReasonContainer}) {
		t.Fatalf("HEVC matroska reasons = %v", plan.Reasons)
	}
	fast := classifyBaseProbe()
	fast.VCodec = "hevc"
	fast.MoovAtEnd = ptrBool(false)
	plan = ClassifyMedia(fast, video)
	if !reflect.DeepEqual(plan.Reasons, []MediaOptimizeReason{ReasonCodec}) {
		t.Fatalf("HEVC faststart reasons = %v", plan.Reasons)
	}
}
