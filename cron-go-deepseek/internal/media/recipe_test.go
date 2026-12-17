package media

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func argValue(args []string, flag string) string {
	for index, arg := range args {
		if arg == flag && index+1 < len(args) {
			return args[index+1]
		}
	}
	return ""
}

func recipeProbe(overrides func(*Probe)) *Probe {
	probe := &Probe{
		FormatName: MOVFormat,
		Container:  "mov",
		Width:      ptrFloat(853),
		Height:     ptrFloat(480),
		FPS:        ptrFloat(50),
		VCodec:     "h264",
		ACodec:     "aac",
		AProfile:   "LC",
		AChannels:  ptrInt(2),
	}
	if overrides != nil {
		overrides(probe)
	}
	return probe
}

func argsForRecipeTest(t *testing.T, kind VariantKind, remux bool, overrides func(*Probe)) []string {
	t.Helper()
	args, err := EncodeArgs("/job/input", "/job/output", recipeProbe(overrides), VariantCopy{Kind: kind, Remux: remux})
	if err != nil {
		t.Fatalf("EncodeArgs: %v", err)
	}
	return args
}

func TestEncodeArgsMP4Recipes(t *testing.T) {
	h264 := argsForRecipeTest(t, VariantH264, false, nil)
	if v := argValue(h264, "-protocol_whitelist"); v != "file,pipe" {
		t.Fatalf("protocol whitelist = %q", v)
	}
	if v := argValue(h264, "-enable_drefs"); v != "0" {
		t.Fatalf("enable_drefs = %q", v)
	}
	if v := argValue(h264, "-threads"); v != "4" {
		t.Fatalf("threads = %q", v)
	}
	threadsIndex := -1
	inputIndex := -1
	for index, arg := range h264 {
		if arg == "-threads" && threadsIndex < 0 {
			threadsIndex = index
		}
		if arg == "-i" && inputIndex < 0 {
			inputIndex = index
		}
	}
	if threadsIndex < 0 || inputIndex < 0 || threadsIndex > inputIndex {
		t.Fatal("-threads must precede -i")
	}
	if v := argValue(h264, "-threads:v"); v != "6" {
		t.Fatalf("threads:v = %q", v)
	}
	if v := argValue(h264, "-map"); v != "0:V:0" {
		t.Fatalf("map = %q", v)
	}
	if !containsArg(h264, "0:a:0?") || !containsArg(h264, "-sn") || !containsArg(h264, "-dn") {
		t.Fatalf("missing optional audio or metadata suppression: %v", h264)
	}
	if v := argValue(h264, "-c:v"); v != "libx264" {
		t.Fatalf("c:v = %q", v)
	}
	if v := argValue(h264, "-crf"); v != "20" {
		t.Fatalf("crf = %q", v)
	}
	if v := argValue(h264, "-maxrate"); v != "5600k" {
		t.Fatalf("maxrate = %q", v)
	}
	if v := argValue(h264, "-c:a"); v != "copy" {
		t.Fatalf("c:a = %q", v)
	}
	if v := argValue(h264, "-movflags"); v != "+faststart" {
		t.Fatalf("movflags = %q", v)
	}
	if v := argValue(h264, "-vf"); v != "scale=852:480,setsar=1,fps=25" {
		t.Fatalf("vf = %q", v)
	}
	if v := argValue(h264, "-fps_mode"); v != "cfr" {
		t.Fatalf("fps_mode = %q", v)
	}
	if v := argValue(h264, "-metadata"); v != EncodeMarker {
		t.Fatalf("metadata = %q", v)
	}

	hevc := argsForRecipeTest(t, VariantHEVC, false, func(probe *Probe) {
		probe.FPS = ptrFloat(22)
		probe.AProfile = "HE-AAC"
	})
	x265Count := 0
	for _, arg := range hevc {
		if arg == "-x265-params" {
			x265Count++
		}
	}
	if x265Count != 1 {
		t.Fatalf("x265 params count = %d", x265Count)
	}
	if v := argValue(hevc, "-x265-params"); v != "vbv-maxrate=3800:vbv-bufsize=7600:pools=6:frame-threads=2" {
		t.Fatalf("x265-params = %q", v)
	}
	if v := argValue(hevc, "-tag:v"); v != "hvc1" {
		t.Fatalf("tag:v = %q", v)
	}
	if v := argValue(hevc, "-c:a"); v != "aac" {
		t.Fatalf("hevc c:a = %q", v)
	}
	if v := argValue(hevc, "-ac"); v != "2" {
		t.Fatalf("hevc ac = %q", v)
	}
	if v := argValue(hevc, "-fps_mode"); v != "passthrough" {
		t.Fatalf("hevc fps_mode = %q", v)
	}

	remux := argsForRecipeTest(t, VariantHEVC, true, nil)
	if v := argValue(remux, "-c:v"); v != "copy" {
		t.Fatalf("remux c:v = %q", v)
	}
	for _, arg := range remux {
		if arg == "-vf" {
			t.Fatal("remux must not have -vf")
		}
	}
	if v := argValue(remux, "-tag:v"); v != "hvc1" {
		t.Fatalf("remux tag:v = %q", v)
	}

	silent := argsForRecipeTest(t, VariantH264, false, func(probe *Probe) {
		probe.ACodec = ""
	})
	for _, arg := range silent {
		if arg == "-c:a" {
			t.Fatal("silent input must not map audio codec")
		}
	}
}

func containsArg(args []string, target string) bool {
	for _, arg := range args {
		if arg == target {
			return true
		}
	}
	return false
}

func TestEncodeArgsVP9AlphaAndAudio(t *testing.T) {
	for _, test := range []struct {
		vcodec  string
		decoder string
	}{
		{"vp8", "libvpx"},
		{"vp9", "libvpx-vp9"},
	} {
		args := argsForRecipeTest(t, VariantVP9, false, func(probe *Probe) {
			probe.VCodec = test.vcodec
			probe.Alpha = true
		})
		inputIndex := -1
		for index, arg := range args {
			if arg == "-i" {
				inputIndex = index
				break
			}
		}
		if inputIndex < 0 {
			t.Fatal("missing -i")
		}
		if v := argValue(args[:inputIndex], "-c:v"); v != test.decoder {
			t.Fatalf("%s decoder = %q; want %q", test.vcodec, v, test.decoder)
		}
		if v := argValue(args, "-pix_fmt"); v != "yuva420p" {
			t.Fatalf("pix_fmt = %q", v)
		}
		if v := argValue(args, "-auto-alt-ref"); v != "0" {
			t.Fatalf("auto-alt-ref = %q", v)
		}
		if v := argValue(args, "-cues_to_front"); v != "1" {
			t.Fatalf("cues_to_front = %q", v)
		}
		if v := argValue(args, "-c:a"); v != "libopus" {
			t.Fatalf("c:a = %q", v)
		}
	}
}

func TestEncodeArgsHDRFiltersAndTags(t *testing.T) {
	args := argsForRecipeTest(t, VariantHEVC, false, func(probe *Probe) {
		probe.HDR = true
		probe.ColorTransfer = "arib-std-b67"
	})
	filter := argValue(args, "-vf")
	for _, fragment := range []string{
		"zscale=t=linear:npl=100:pin=bt2020:min=bt2020nc:tin=arib-std-b67",
		"tonemap=hable:desat=0",
		"sidedata=mode=delete:type=DOVI_METADATA",
	} {
		if !strings.Contains(filter, fragment) {
			t.Fatalf("HDR filter missing %q: %q", fragment, filter)
		}
	}
	if v := argValue(args, "-color_primaries"); v != "bt709" {
		t.Fatalf("color_primaries = %q", v)
	}
	if v := argValue(args, "-color_trc"); v != "bt709" {
		t.Fatalf("color_trc = %q", v)
	}
	if v := argValue(args, "-colorspace"); v != "bt709" {
		t.Fatalf("colorspace = %q", v)
	}
}

func TestEncodeArgsWebPRecipe(t *testing.T) {
	animated := argsForRecipeTest(t, VariantWebP, false, func(probe *Probe) {
		probe.Animated = true
		probe.Container = "gif"
	})
	if v := argValue(animated, "-c:v"); v != "libwebp_anim" {
		t.Fatalf("animated c:v = %q", v)
	}
	if v := argValue(animated, "-fps_mode"); v != "passthrough" {
		t.Fatalf("animated fps_mode = %q", v)
	}
	if v := argValue(animated, "-loop"); v != "0" {
		t.Fatalf("loop = %q", v)
	}
	if v := argValue(animated, "-quality"); v != "80" {
		t.Fatalf("quality = %q", v)
	}
	if argValue(animated, "-frames:v") != "" {
		t.Fatal("animated WebP must not set -frames:v")
	}
	if !containsArg(animated, "-min_delay") {
		t.Fatal("GIF input must set -min_delay")
	}
	still := argsForRecipeTest(t, VariantWebP, false, nil)
	if v := argValue(still, "-c:v"); v != "libwebp" {
		t.Fatalf("still c:v = %q", v)
	}
	if v := argValue(still, "-frames:v"); v != "1" {
		t.Fatalf("still frames:v = %q", v)
	}
}

func TestEncodeArgsNarrowImageError(t *testing.T) {
	probe := recipeProbe(func(p *Probe) {
		p.Width = ptrFloat(1)
		p.Height = ptrFloat(1)
	})
	if _, err := EncodeArgs("in", "out", probe, VariantCopy{Kind: VariantWebP}); err != nil {
		t.Fatalf("image 1x1 is valid WebP: %v", err)
	}
	videoProbe := recipeProbe(func(p *Probe) {
		p.Width = ptrFloat(1)
		p.Height = ptrFloat(1)
	})
	if _, err := EncodeArgs("in", "out", videoProbe, VariantCopy{Kind: VariantH264}); err == nil {
		t.Fatal("1x1 video must fail even-dimension check")
	}
}

func TestEncodeTimeoutBounds(t *testing.T) {
	if got := EncodeTimeout(nil); got != 120*time.Second {
		t.Fatalf("EncodeTimeout(nil) = %v", got)
	}
	if got := EncodeTimeout(ptrFloat(40)); got != 320*time.Second {
		t.Fatalf("EncodeTimeout(40) = %v", got)
	}
	if got := EncodeTimeout(ptrFloat(600)); got != 1200*time.Second {
		t.Fatalf("EncodeTimeout(600) = %v", got)
	}
}

func TestFFmpegInputVariants(t *testing.T) {
	probe := recipeProbe(func(p *Probe) {
		p.Alpha = true
		p.VCodec = "vp9"
		p.Container = "gif"
	})
	got := FFmpegInput("/job/in", probe)
	wantPrefix := []string{
		"-protocol_whitelist", "file,pipe", "-format_whitelist", MOVFormat, "-threads", "4",
		"-enable_drefs", "0", "-c:v", "libvpx-vp9", "-min_delay", "0", "-i", "/job/in",
	}
	if !reflect.DeepEqual(got, wantPrefix) {
		t.Fatalf("FFmpegInput = %v; want %v", got, wantPrefix)
	}
}
