package media

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

var videoCodecArgs = map[VariantKind][]string{
	VariantH264: {
		"-c:v", "libx264", "-preset", "slow", "-crf", "20",
		"-maxrate", strconv.Itoa(BitrateCapH264) + "k", "-bufsize", "11200k",
		"-profile:v", "high",
	},
	VariantHEVC: {
		"-c:v", "libx265", "-preset", "medium", "-crf", "24",
		"-x265-params", fmt.Sprintf("vbv-maxrate=%d:vbv-bufsize=7600:pools=6:frame-threads=2", BitrateCapHEVC),
	},
	VariantVP9: {
		"-c:v", "libvpx-vp9", "-deadline", "good", "-cpu-used", "4", "-row-mt", "1",
		"-crf", "32", "-b:v", strconv.Itoa(BitrateCapVP9) + "k",
	},
}

var hdrSideDataTypes = []string{
	"MASTERING_DISPLAY_METADATA",
	"CONTENT_LIGHT_LEVEL",
	"DYNAMIC_HDR_PLUS",
	"DYNAMIC_HDR_VIVID",
	"DOVI_RPU_BUFFER",
	"DOVI_METADATA",
	"AMBIENT_VIEWING_ENVIRONMENT",
}

// FFmpegInputArgs builds the bounded input options and decoder overrides for
// reading path according to probe.
func FFmpegInputArgs(path string, probe Probe) []string {
	args := []string{
		"-protocol_whitelist", "file,pipe",
		"-format_whitelist", probe.FormatName,
		"-threads", "4",
	}
	if probe.FormatName == MovFormat {
		args = append(args, "-enable_drefs", "0")
	}
	if probe.Alpha && probe.VCodec == "vp8" {
		args = append(args, "-c:v", "libvpx")
	}
	if probe.Alpha && probe.VCodec == "vp9" {
		args = append(args, "-c:v", "libvpx-vp9")
	}
	if probe.Container == ContainerGIF {
		args = append(args, "-min_delay", "0")
	}
	return append(args, "-i", path)
}

func dropHDRSideData() []string {
	out := make([]string, len(hdrSideDataTypes))
	for i, t := range hdrSideDataTypes {
		out[i] = "sidedata=mode=delete:type=" + t
	}
	return out
}

func hdrFilters(probe Probe) []string {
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
	w := float64(probe.CodedWidth)
	if w == 0 {
		w = probe.Width
	}
	h := float64(probe.CodedHeight)
	if h == 0 {
		h = probe.Height
	}
	oddSize := math.Mod(w, 2) != 0 || math.Mod(h, 2) != 0
	pixFmtFilter := "format=yuv420p"
	if oddSize {
		pixFmtFilter = "format=yuv444p"
	}
	out := []string{
		"zscale=" + strings.Join(first, ":"),
		"format=gbrpf32le",
		"zscale=p=bt709",
		"tonemap=hable:desat=0",
		"zscale=t=bt709:m=bt709:r=tv",
		pixFmtFilter,
	}
	return append(out, dropHDRSideData()...)
}

// EncodeArgs constructs the complete ffmpeg argument list for producing copySpec
// from input into output.
func EncodeArgs(input, output string, probe Probe, copySpec Copy) ([]string, error) {
	if _, ok := VariantFile(copySpec.Kind); !ok {
		return nil, fmt.Errorf("unsupported media variant kind: %q", copySpec.Kind)
	}
	kind := copySpec.Kind
	remux := copySpec.Remux
	image := kind == VariantWebP
	hdrAlpha := kind == VariantVP9 && !remux && probe.HDR && probe.Alpha

	args := FFmpegInputArgs(input, probe)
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
		width, height := TargetSize(probe.Width, probe.Height, image)
		if width <= 0 || height <= 0 {
			return nil, errors.New("Media is too narrow for the output pixel format")
		}
		var filters []string
		if !image && probe.HDR && !hdrAlpha {
			filters = append(filters, hdrFilters(probe)...)
		} else if !image && probe.HasDolbyVision {
			filters = append(filters, dropHDRSideData()...)
		}
		// FFmpeg autorotates before the user filter chain, so scale takes display orientation.
		filters = append(filters, fmt.Sprintf("scale=%d:%d", width, height), "setsar=1")
		var (
			fps    int
			hasFPS bool
		)
		if !image {
			fps, hasFPS = TargetFPS(probe.FPS)
			if hasFPS {
				filters = append(filters, fmt.Sprintf("fps=%d", fps))
			}
		}
		if hdrAlpha {
			// Tone mapping uses RGB without alpha. Keep the decoded mask alongside it until the merge.
			color := strings.Join(hdrFilters(probe), ",")
			graph := fmt.Sprintf(
				"[0:V:0]split=2[color][mask];[color]%s[sdr];[mask]alphaextract[alpha];[sdr][alpha]alphamerge,%s[video]",
				color, strings.Join(filters, ","),
			)
			args = append(args, "-filter_complex", graph, "-map", "[video]")
		} else {
			args = append(args, "-vf", strings.Join(filters, ","))
		}

		fpsMode := "passthrough"
		if hasFPS {
			fpsMode = "cfr"
		}
		encTimeBase := "demux"
		if image {
			encTimeBase = "1:1000"
		} else if hasFPS {
			encTimeBase = "filter"
		}
		args = append(args, "-fps_mode", fpsMode, "-enc_time_base", encTimeBase, "-threads:v", "6")

		if image {
			codec := "libwebp"
			if probe.Animated {
				codec = "libwebp_anim"
			}
			args = append(args, "-c:v", codec, "-quality", "80", "-loop", "0")
			if !probe.Animated {
				args = append(args, "-frames:v", "1")
			}
		} else {
			pixFmt := "yuv420p"
			if probe.Alpha && kind == VariantVP9 {
				pixFmt = "yuva420p"
			}
			args = append(args, videoCodecArgs[kind]...)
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
			args = append(args, "-c:a", "libopus", "-b:a", strconv.Itoa(AudioBitrateOpusKbps)+"k", "-ac", "2")
		} else if CanCopyMP4Audio(probe) {
			args = append(args, "-c:a", "copy")
		} else {
			args = append(args, "-c:a", "aac", "-b:a", strconv.Itoa(AudioBitrateAACKbps)+"k", "-ac", "2")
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

// VariantKey derives a randomized object key under the original asset's
// directory (or bucket root when s3Key has no slash).
func VariantKey(s3Key string, kind VariantKind) (string, error) {
	spec, ok := VariantFile(kind)
	if !ok {
		return "", fmt.Errorf("unsupported media variant kind: %q", kind)
	}
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	prefix := ""
	if idx := strings.LastIndexByte(s3Key, '/'); idx >= 0 {
		prefix = s3Key[:idx+1]
	}
	return fmt.Sprintf("%sopt/%s-%s.%s", prefix, hex.EncodeToString(raw[:]), kind, spec.Ext), nil
}
