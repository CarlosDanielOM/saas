package media

import (
	"math"
	"strconv"
	"strings"
)

const (
	VideoLongSide          = 1920
	VideoShortSide         = 1080
	MaxInputVideoLongSide  = 3840
	MaxInputVideoShortSide = 2160
	MaxInputVideoSeconds   = 600
	MaxInputImageSide      = 8192
	MaxAnimationFrames     = 1000
	MaxAnimationPixels     = 400_000_000
	MaxVideoFPS            = 30.5
	MaxVideoKbps           = 6000
)

// jsNumber parses a number with JavaScript Number(string) semantics for the
// simple numeric strings found in ffprobe metadata. Missing/non-finite values
// are reported as math.NaN.
func jsNumber(value string) float64 {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 0
	}
	value64, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		return math.NaN()
	}
	return value64
}

// Rational parses "num:den" or "num/den" and returns a positive finite rate.
func Rational(value string) (float64, bool) {
	if value == "" {
		return 0, false
	}
	numerator, denominator := value, "1"
	if index := strings.IndexAny(value, ":/"); index >= 0 {
		numerator = value[:index]
		rest := value[index+1:]
		if next := strings.IndexAny(rest, ":/"); next >= 0 {
			rest = rest[:next]
		}
		denominator = rest
	}
	rate := jsNumber(numerator) / jsNumber(denominator)
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 {
		return 0, false
	}
	return rate, true
}

// AverageFPS picks a usable average frame rate, falling back to r_frame_rate
// only when avg_frame_rate is explicitly 0/0 (up to 120 fps).
func AverageFPS(average, nominal string) (float64, bool) {
	if fps, ok := Rational(average); ok {
		return fps, true
	}
	if average != "" && average != "0/0" {
		return 0, false
	}
	fallback, ok := Rational(nominal)
	if ok && fallback <= 120 {
		return fallback, true
	}
	return 0, false
}

// TargetFPS returns the downsampled frame-rate target for values above
// MaxVideoFPS, if any.
func TargetFPS(fps *float64) (int, bool) {
	if fps == nil || *fps <= MaxVideoFPS {
		return 0, false
	}
	if *fps >= 49 && *fps <= 51 {
		return 25, true
	}
	return 30, true
}

// DisplaySize applies SAR before rotation, matching geometry.ts.
func DisplaySize(width, height float64, sar string, rotation int) (float64, float64) {
	displayWidth := width
	if ratio, ok := Rational(sar); ok {
		displayWidth = width * ratio
	}
	if rotation == 90 || rotation == 270 {
		return height, displayWidth
	}
	return displayWidth, height
}

// ExceedsBox reports whether either orientation side exceeds the bounds.
func ExceedsBox(width, height float64, long, short float64) bool {
	return math.Max(width, height) > long || math.Min(width, height) > short
}

// TargetSize fits the source into the orientation-aware output bounds without
// upscaling. Video sides are rounded down to even numbers; WebP keeps any side.
func TargetSize(width, height float64, image bool) (int, int) {
	maxWidth := float64(VideoLongSide)
	maxHeight := float64(VideoShortSide)
	if !image && height > width {
		maxWidth = VideoShortSide
		maxHeight = VideoLongSide
	}
	scale := math.Min(1, math.Min(maxWidth/width, maxHeight/height))
	step := 2.0
	if image {
		step = 1
	}
	return int(math.Floor((width*scale+1e-8)/step) * step),
		int(math.Floor((height*scale+1e-8)/step) * step)
}
