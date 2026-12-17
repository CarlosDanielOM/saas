package media

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// EncodeMarker identifies media-optimize encoder processes (including legacy
// processes started before the environment marker).
const EncodeMarker = "comment=dima-media-optimize"

// VariantFileDef describes one published variant format.
type VariantFileDef struct {
	Ext      string
	MimeType string
	Codec    string
}

// VariantFiles matches VARIANT_FILE from recipe.ts.
var VariantFiles = map[VariantKind]VariantFileDef{
	VariantH264: {Ext: "mp4", MimeType: "video/mp4", Codec: "h264"},
	VariantHEVC: {Ext: "mp4", MimeType: "video/mp4", Codec: "hevc"},
	VariantVP9:  {Ext: "webm", MimeType: "video/webm", Codec: "vp9"},
	VariantWebP: {Ext: "webp", MimeType: "image/webp", Codec: "webp"},
}

// VideoBitrateCapKbps matches VIDEO_BITRATE_CAP_KBPS from recipe.ts.
var VideoBitrateCapKbps = map[VariantKind]float64{
	VariantH264: 5600,
	VariantHEVC: 3800,
	VariantVP9:  3600,
}

// AudioBitrateKbps matches AUDIO_BITRATE_KBPS from recipe.ts.
var AudioBitrateKbps = map[string]float64{
	"aac":  160,
	"opus": 128,
}

var encodeCodecs = map[VariantKind][]string{
	VariantH264: {"-c:v", "libx264", "-preset", "slow", "-crf", "20", "-maxrate", "5600k", "-bufsize", "11200k", "-profile:v", "high"},
	VariantHEVC: {"-c:v", "libx265", "-preset", "medium", "-crf", "24", "-x265-params", "vbv-maxrate=3800:vbv-bufsize=7600:pools=6:frame-threads=2"},
	VariantVP9:  {"-c:v", "libvpx-vp9", "-deadline", "good", "-cpu-used", "4", "-row-mt", "1", "-crf", "32", "-b:v", "3600k"},
}

// FFmpegInput builds the bounded local-input arguments for ffmpeg. It limits
// the protocol whitelist to local files/pipes, selects the probed demuxer,
// disables MOV external data references, and selects the alpha-preserving
// VP8/VP9 decoders.
func FFmpegInput(path string, probe *Probe) []string {
	args := []string{"-protocol_whitelist", "file,pipe", "-format_whitelist", probe.FormatName, "-threads", "4"}
	if probe.FormatName == MOVFormat {
		args = append(args, "-enable_drefs", "0")
	}
	if probe.Alpha && probe.VCodec == "vp8" {
		args = append(args, "-c:v", "libvpx")
	}
	if probe.Alpha && probe.VCodec == "vp9" {
		args = append(args, "-c:v", "libvpx-vp9")
	}
	if probe.Container == "gif" {
		args = append(args, "-min_delay", "0")
	}
	return append(args, "-i", path)
}

func dropHdrSideData() []string {
	types := []string{
		"MASTERING_DISPLAY_METADATA",
		"CONTENT_LIGHT_LEVEL",
		"DYNAMIC_HDR_PLUS",
		"DYNAMIC_HDR_VIVID",
		"DOVI_RPU_BUFFER",
		"DOVI_METADATA",
		"AMBIENT_VIEWING_ENVIRONMENT",
	}
	out := make([]string, 0, len(types))
	for _, sideDataType := range types {
		out = append(out, "sidedata=mode=delete:type="+sideDataType)
	}
	return out
}

func hdrFilters(probe *Probe) []string {
	first := []string{"t=linear", "npl=100"}
	if probe.ColorPrimaries == "" || probe.ColorPrimaries == "unknown" {
		first = append(first, "pin=bt2020")
	}
	if probe.ColorSpace == "" || probe.ColorSpace == "unknown" {
		first = append(first, "min=bt2020nc")
	}
	if probe.ColorTransfer == "smpte2084" || probe.ColorTransfer == "arib-std-b67" {
		first = append(first, "tin="+probe.ColorTransfer)
	}
	oddSize := false
	if value := firstNonNilFloat(probe.CodedWidth, probe.Width); value != nil {
		oddSize = math.Mod(*value, 2) != 0
	}
	if !oddSize {
		if value := firstNonNilFloat(probe.CodedHeight, probe.Height); value != nil {
			oddSize = math.Mod(*value, 2) != 0
		}
	}
	pixelFormat := "format=yuv420p"
	if oddSize {
		pixelFormat = "format=yuv444p"
	}
	return append([]string{
		"zscale=" + strings.Join(first, ":"),
		"format=gbrpf32le",
		"zscale=p=bt709",
		"tonemap=hable:desat=0",
		"zscale=t=bt709:m=bt709:r=tv",
		pixelFormat,
	}, dropHdrSideData()...)
}

func firstNonNilFloat(values ...*float64) *float64 {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// EncodeTimeout is the ffmpeg encode timeout: 8 seconds per runtime second,
// clamped to 2..20 minutes.
func EncodeTimeout(durationSec *float64) time.Duration {
	seconds := 0.0
	if durationSec != nil {
		seconds = *durationSec
	}
	milliseconds := math.Min(20*60_000, math.Max(120_000, 8000*seconds))
	if math.IsNaN(milliseconds) || milliseconds < 120_000 {
		milliseconds = 120_000
	}
	if milliseconds > 20*60_000 {
		milliseconds = 20 * 60_000
	}
	return time.Duration(milliseconds * float64(time.Millisecond))
}

// EncodeArgs builds the exact recipe.ts ffmpeg argument list for one variant.
func EncodeArgs(input, output string, probe *Probe, copy VariantCopy) ([]string, error) {
	if probe == nil {
		return nil, errors.New("media: nil probe")
	}
	kind := copy.Kind
	remux := copy.Remux
	image := kind == VariantWebP
	hdrAlpha := kind == VariantVP9 && !remux && probe.HDR && probe.Alpha
	args := FFmpegInput(input, probe)
	if !hdrAlpha {
		args = append(args, "-map", "0:V:0")
	}
	args = append(args, "-sn", "-dn", "-map_chapters", "-1", "-map_metadata", "-1")
	if image {
		args = append(args, "-an")
	} else {
		args = append(args, "-map", "0:a:0?")
	}

	if remux {
		args = append(args, "-c:v", "copy")
	} else {
		if probe.Width == nil || probe.Height == nil {
			return nil, errors.New("Media is too narrow for the output pixel format")
		}
		width, height := TargetSize(*probe.Width, *probe.Height, image)
		if width == 0 || height == 0 {
			return nil, errors.New("Media is too narrow for the output pixel format")
		}
		filters := make([]string, 0, 8)
		if !image && probe.HDR && !hdrAlpha {
			filters = append(filters, hdrFilters(probe)...)
		} else if !image && probe.HasDolbyVision {
			filters = append(filters, dropHdrSideData()...)
		}
		// FFmpeg autorotates before the user filter chain, so scale takes the display orientation.
		filters = append(filters, fmt.Sprintf("scale=%d:%d", width, height), "setsar=1")
		fps := 0
		hasFPS := false
		if !image {
			if target, ok := TargetFPS(probe.FPS); ok {
				fps = target
				hasFPS = true
			}
		}
		if hasFPS {
			filters = append(filters, fmt.Sprintf("fps=%d", fps))
		}
		if hdrAlpha {
			// Tone mapping uses RGB without alpha. Keep the decoded mask alongside it until the merge.
			color := strings.Join(hdrFilters(probe), ",")
			filterComplex := fmt.Sprintf("[0:V:0]split=2[color][mask];[color]%s[sdr];[mask]alphaextract[alpha];[sdr][alpha]alphamerge,%s[video]",
				color, strings.Join(filters, ","))
			args = append(args, "-filter_complex", filterComplex, "-map", "[video]")
		} else {
			args = append(args, "-vf", strings.Join(filters, ","))
		}
		fpsMode := "passthrough"
		if hasFPS {
			fpsMode = "cfr"
		}
		timeBase := "demux"
		if image {
			timeBase = "1:1000"
		} else if hasFPS {
			timeBase = "filter"
		}
		args = append(args, "-fps_mode", fpsMode, "-enc_time_base", timeBase, "-threads:v", "6")
		if image {
			webpCodec := "libwebp"
			if probe.Animated {
				webpCodec = "libwebp_anim"
			}
			args = append(args, "-c:v", webpCodec, "-quality", "80", "-loop", "0")
			if !probe.Animated {
				args = append(args, "-frames:v", "1")
			}
		} else {
			codecArgs, ok := encodeCodecs[kind]
			if !ok {
				return nil, fmt.Errorf("media: unsupported encode kind %q", kind)
			}
			args = append(args, codecArgs...)
			pixFmt := "yuv420p"
			if probe.Alpha && kind == VariantVP9 {
				pixFmt = "yuva420p"
			}
			args = append(args, "-pix_fmt", pixFmt)
			if probe.Alpha && kind == VariantVP9 {
				args = append(args, "-auto-alt-ref", "0")
			}
			if probe.HDR || probe.HasDolbyVision || probe.ColorPrimaries == "" || probe.ColorPrimaries == "unknown" {
				args = append(args, "-color_primaries", "bt709")
			}
			if probe.HDR || probe.HasDolbyVision || probe.ColorTransfer == "" || probe.ColorTransfer == "unknown" {
				args = append(args, "-color_trc", "bt709")
			}
			if probe.HDR || probe.HasDolbyVision || probe.ColorSpace == "" || probe.ColorSpace == "unknown" {
				args = append(args, "-colorspace", "bt709")
			}
		}
	}

	if !image && probe.ACodec != "" {
		if kind == VariantVP9 {
			args = append(args, "-c:a", "libopus", "-b:a", fmt.Sprintf("%dk", int(AudioBitrateKbps["opus"])), "-ac", "2")
		} else if CanCopyMp4Audio(probe) {
			args = append(args, "-c:a", "copy")
		} else {
			args = append(args, "-c:a", "aac", "-b:a", fmt.Sprintf("%dk", int(AudioBitrateKbps["aac"])), "-ac", "2")
		}
	}
	if kind == VariantH264 || kind == VariantHEVC {
		args = append(args, "-movflags", "+faststart")
	}
	if kind == VariantHEVC {
		args = append(args, "-tag:v", "hvc1")
	}
	if kind == VariantVP9 {
		args = append(args, "-cues_to_front", "1")
	}
	return append(args, "-metadata", EncodeMarker, output), nil
}
