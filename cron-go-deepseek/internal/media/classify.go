package media

import (
	"regexp"
	"strings"
)

// AssetInfo is the asset metadata classifyMedia reads.
type AssetInfo struct {
	MimeType  string
	MediaType string // video, audio, image, gif
}

var h264Profiles = regexp.MustCompile(`(?i)^(constrained baseline|baseline|main|high)$`)

// CanCopyMp4Audio reports whether AAC-LC mono/stereo can be stream-copied into
// an MP4 variant.
func CanCopyMp4Audio(probe *Probe) bool {
	if probe == nil {
		return false
	}
	return probe.ACodec == "aac" && probe.AProfile == "LC" &&
		probe.AChannels != nil && (*probe.AChannels == 1 || *probe.AChannels == 2)
}

func plan(reasons []MediaOptimizeReason, copies ...VariantCopy) MediaOptimizePlan {
	if reasons == nil {
		reasons = make([]MediaOptimizeReason, 0)
	}
	if copies == nil {
		copies = make([]VariantCopy, 0)
	}
	status := "skipped"
	if len(copies) > 0 {
		status = "pending"
	}
	return MediaOptimizePlan{Status: status, Reasons: reasons, Copies: copies}
}

func variantCopy(kind VariantKind, remux bool) VariantCopy {
	return VariantCopy{Kind: kind, Remux: remux}
}

func floatValue(value *float64) float64 {
	if value == nil {
		return 0
	}
	return *value
}

func intValue(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

// ClassifyMedia is the pure decision from a probe plus the asset's MIME and
// media type. No I/O.
func ClassifyMedia(probe *Probe, asset AssetInfo) MediaOptimizePlan {
	if probe == nil {
		return plan([]MediaOptimizeReason{ReasonUnsupported})
	}
	width := floatValue(probe.Width)
	height := floatValue(probe.Height)
	if asset.MediaType == "audio" || (probe.VCodec == "" && probe.ACodec != "") {
		return plan([]MediaOptimizeReason{ReasonAudio})
	}
	if strings.ToLower(asset.MimeType) == "image/svg+xml" || width == 0 || height == 0 || probe.VCodec == "" {
		return plan([]MediaOptimizeReason{ReasonUnsupported})
	}
	if probe.Container == "image" || probe.Container == "gif" || probe.Container == "apng" {
		if probe.VCodec == "webp" && probe.Animated {
			return plan([]MediaOptimizeReason{ReasonImage})
		}
		if width > MaxInputImageSide || height > MaxInputImageSide ||
			float64(intValue(probe.Frames)) > MaxAnimationFrames ||
			(probe.Animated && width*height*float64(intValue(probe.Frames)) > MaxAnimationPixels) {
			return plan([]MediaOptimizeReason{ReasonTooLarge})
		}
		if probe.Animated && len(probe.FrameDurationsMs) == 0 {
			return plan([]MediaOptimizeReason{ReasonUnsupported})
		}
		return plan([]MediaOptimizeReason{ReasonImage}, variantCopy(VariantWebP, false))
	}
	codedWidth := width
	if probe.CodedWidth != nil {
		codedWidth = *probe.CodedWidth
	}
	codedHeight := height
	if probe.CodedHeight != nil {
		codedHeight = *probe.CodedHeight
	}
	if ExceedsBox(width, height, MaxInputVideoLongSide, MaxInputVideoShortSide) ||
		ExceedsBox(codedWidth, codedHeight, MaxInputVideoLongSide, MaxInputVideoShortSide) ||
		floatValue(probe.DurationSec) > MaxInputVideoSeconds {
		return plan([]MediaOptimizeReason{ReasonTooLarge})
	}
	limits := make([]MediaOptimizeReason, 0, 3)
	if ExceedsBox(width, height, VideoLongSide, VideoShortSide) {
		limits = append(limits, ReasonResolution)
	}
	if floatValue(probe.FPS) > MaxVideoFPS {
		limits = append(limits, ReasonFPS)
	}
	if floatValue(probe.BitrateKbps) > MaxVideoKbps {
		limits = append(limits, ReasonBitrate)
	}
	modernWebm := probe.Container == "webm" && (probe.VCodec == "vp8" || probe.VCodec == "vp9")
	hdr := probe.HDR || probe.HasDolbyVision
	if probe.Alpha {
		if len(limits) == 0 && modernWebm && !hdr {
			return plan([]MediaOptimizeReason{})
		}
		return plan(append(limits, ReasonAlpha), variantCopy(VariantVP9, false))
	}
	if len(limits) > 0 {
		return plan(limits, variantCopy(VariantVP9, false), variantCopy(VariantHEVC, false), variantCopy(VariantH264, false))
	}
	browserPixels := probe.PixFmt == "yuv420p" || probe.PixFmt == "yuvj420p"
	if probe.VCodec == "hevc" {
		if hdr || !browserPixels {
			reason := ReasonPixelFormat
			if hdr {
				reason = ReasonHDR
			}
			return plan([]MediaOptimizeReason{reason}, variantCopy(VariantHEVC, false), variantCopy(VariantH264, false))
		}
		moovAtFront := probe.MoovAtEnd != nil && !*probe.MoovAtEnd
		if probe.Container != "mp4" || !moovAtFront {
			secondReason := ReasonContainer
			if probe.Container == "mp4" {
				secondReason = ReasonIndex
			}
			return plan([]MediaOptimizeReason{ReasonCodec, secondReason}, variantCopy(VariantHEVC, true), variantCopy(VariantH264, false))
		}
		return plan([]MediaOptimizeReason{ReasonCodec}, variantCopy(VariantH264, false))
	}
	if modernWebm && browserPixels && !hdr {
		return plan([]MediaOptimizeReason{})
	}
	if probe.VCodec != "h264" {
		reason := ReasonCodec
		if hdr {
			reason = ReasonHDR
		}
		return plan([]MediaOptimizeReason{reason}, variantCopy(VariantH264, false))
	}
	if hdr {
		return plan([]MediaOptimizeReason{ReasonHDR}, variantCopy(VariantH264, false))
	}
	if probe.PixFmt != "yuv420p" || !h264Profiles.MatchString(probe.VProfile) {
		return plan([]MediaOptimizeReason{ReasonPixelFormat}, variantCopy(VariantH264, false))
	}
	if probe.ACodec != "" && !CanCopyMp4Audio(probe) {
		return plan([]MediaOptimizeReason{ReasonAudioCodec}, variantCopy(VariantH264, false))
	}
	if probe.Container != "mp4" && probe.Container != "mov" {
		return plan([]MediaOptimizeReason{ReasonContainer}, variantCopy(VariantH264, false))
	}
	if probe.Container == "mov" {
		return plan([]MediaOptimizeReason{ReasonContainer}, variantCopy(VariantH264, true))
	}
	if probe.MoovAtEnd != nil && !*probe.MoovAtEnd {
		return plan([]MediaOptimizeReason{})
	}
	return plan([]MediaOptimizeReason{ReasonIndex}, variantCopy(VariantH264, true))
}
