package media

import (
	"regexp"
	"strings"
)

var h264BrowserProfileRe = regexp.MustCompile(`(?i)^(constrained baseline|baseline|main|high)$`)

// CanCopyMP4Audio reports whether the probed audio stream is browser-safe AAC-LC
// mono or stereo that can be stream-copied into MP4.
func CanCopyMP4Audio(probe Probe) bool {
	return probe.ACodec == "aac" && probe.AProfile == "LC" && (probe.AChannels == 1 || probe.AChannels == 2)
}

func makePlan(reasons []OptimizeReason, copies ...Copy) Plan {
	status := StatusSkipped
	if len(copies) > 0 {
		status = StatusPending
	}
	if reasons == nil {
		reasons = []OptimizeReason{}
	}
	if copies == nil {
		copies = []Copy{}
	}
	return Plan{
		Status:  status,
		Reasons: reasons,
		Copies:  copies,
	}
}

// ClassifyMedia decides purely from probe facts and asset metadata whether to
// skip an asset or which optimized copies to generate.
func ClassifyMedia(probe Probe, asset AssetInfo) Plan {
	if asset.MediaType == MediaTypeAudio || (probe.VCodec == "" && probe.ACodec != "") {
		return makePlan([]OptimizeReason{ReasonAudio})
	}
	if strings.EqualFold(asset.MIMEType, "image/svg+xml") || probe.Width <= 0 || probe.Height <= 0 || probe.VCodec == "" {
		return makePlan([]OptimizeReason{ReasonUnsupported})
	}
	if probe.Container == ContainerImage || probe.Container == ContainerGIF || probe.Container == ContainerAPNG {
		if probe.VCodec == "webp" && probe.Animated {
			return makePlan([]OptimizeReason{ReasonImage})
		}
		frames := 0
		if probe.Frames != nil {
			frames = *probe.Frames
		}
		if probe.Width > MaxInputImageSide || probe.Height > MaxInputImageSide ||
			frames > MaxAnimationFrames ||
			(probe.Animated && probe.Width*probe.Height*float64(frames) > float64(MaxAnimationPixels)) {
			return makePlan([]OptimizeReason{ReasonTooLarge})
		}
		if probe.Animated && len(probe.FrameDurationsMs) == 0 {
			return makePlan([]OptimizeReason{ReasonUnsupported})
		}
		return makePlan([]OptimizeReason{ReasonImage}, Copy{Kind: VariantWebP})
	}

	codedW := float64(probe.CodedWidth)
	if codedW <= 0 {
		codedW = probe.Width
	}
	codedH := float64(probe.CodedHeight)
	if codedH <= 0 {
		codedH = probe.Height
	}
	dur := 0.0
	if probe.DurationSec != nil {
		dur = *probe.DurationSec
	}
	if ExceedsBox(probe.Width, probe.Height, MaxInputVideoLongSide, MaxInputVideoShortSide) ||
		ExceedsBox(codedW, codedH, MaxInputVideoLongSide, MaxInputVideoShortSide) ||
		dur > MaxInputVideoSeconds {
		return makePlan([]OptimizeReason{ReasonTooLarge})
	}

	var limits []OptimizeReason
	if ExceedsBox(probe.Width, probe.Height, VideoLongSide, VideoShortSide) {
		limits = append(limits, ReasonResolution)
	}
	if probe.FPS != nil && *probe.FPS > MaxVideoFPS {
		limits = append(limits, ReasonFPS)
	}
	if probe.BitrateKbps != nil && *probe.BitrateKbps > MaxVideoKbps {
		limits = append(limits, ReasonBitrate)
	}

	modernWebm := probe.Container == ContainerWebM && (probe.VCodec == "vp8" || probe.VCodec == "vp9")
	hdr := probe.HDR || probe.HasDolbyVision
	if probe.Alpha {
		if len(limits) == 0 && modernWebm && !hdr {
			return makePlan(nil)
		}
		reasons := append(append([]OptimizeReason{}, limits...), ReasonAlpha)
		return makePlan(reasons, Copy{Kind: VariantVP9})
	}
	if len(limits) > 0 {
		return makePlan(limits, Copy{Kind: VariantVP9}, Copy{Kind: VariantHEVC}, Copy{Kind: VariantH264})
	}

	browserPixels := probe.PixFmt == "yuv420p" || probe.PixFmt == "yuvj420p"
	if probe.VCodec == "hevc" {
		if hdr || !browserPixels {
			reason := ReasonPixelFormat
			if hdr {
				reason = ReasonHDR
			}
			return makePlan([]OptimizeReason{reason}, Copy{Kind: VariantHEVC}, Copy{Kind: VariantH264})
		}
		if probe.Container != ContainerMP4 || probe.MoovAtEnd == nil || *probe.MoovAtEnd {
			second := ReasonContainer
			if probe.Container == ContainerMP4 {
				second = ReasonIndex
			}
			return makePlan([]OptimizeReason{ReasonCodec, second}, Copy{Kind: VariantHEVC, Remux: true}, Copy{Kind: VariantH264})
		}
		return makePlan([]OptimizeReason{ReasonCodec}, Copy{Kind: VariantH264})
	}
	if modernWebm && browserPixels && !hdr {
		return makePlan(nil)
	}
	if probe.VCodec != "h264" {
		reason := ReasonCodec
		if hdr {
			reason = ReasonHDR
		}
		return makePlan([]OptimizeReason{reason}, Copy{Kind: VariantH264})
	}
	if hdr {
		return makePlan([]OptimizeReason{ReasonHDR}, Copy{Kind: VariantH264})
	}
	if probe.PixFmt != "yuv420p" || !h264BrowserProfileRe.MatchString(probe.VProfile) {
		return makePlan([]OptimizeReason{ReasonPixelFormat}, Copy{Kind: VariantH264})
	}
	if probe.ACodec != "" && !CanCopyMP4Audio(probe) {
		return makePlan([]OptimizeReason{ReasonAudioCodec}, Copy{Kind: VariantH264})
	}
	if probe.Container != ContainerMP4 && probe.Container != ContainerMOV {
		return makePlan([]OptimizeReason{ReasonContainer}, Copy{Kind: VariantH264})
	}
	if probe.Container == ContainerMOV {
		return makePlan([]OptimizeReason{ReasonContainer}, Copy{Kind: VariantH264, Remux: true})
	}
	if probe.MoovAtEnd != nil && !*probe.MoovAtEnd {
		return makePlan(nil)
	}
	return makePlan([]OptimizeReason{ReasonIndex}, Copy{Kind: VariantH264, Remux: true})
}
