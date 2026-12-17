package media

import (
	"math"
	"strconv"
	"strings"
)

func parseJSFiniteFloat(s string) (float64, bool) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return 0, true
	}
	v, err := strconv.ParseFloat(trimmed, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

// Rational parses an ffprobe ratio ("30000/1001", "16:9", "30") into a positive
// finite float64.
func Rational(value string) (float64, bool) {
	if value == "" {
		return 0, false
	}
	numStr := value
	denStr := "1"
	if idx := strings.IndexAny(value, ":/"); idx >= 0 {
		numStr = value[:idx]
		rest := value[idx+1:]
		if idx2 := strings.IndexAny(rest, ":/"); idx2 >= 0 {
			denStr = rest[:idx2]
		} else {
			denStr = rest
		}
	}
	num, ok1 := parseJSFiniteFloat(numStr)
	den, ok2 := parseJSFiniteFloat(denStr)
	if !ok1 || !ok2 || den == 0 {
		return 0, false
	}
	rate := num / den
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 {
		return 0, false
	}
	return rate, true
}

// AverageFPS returns the usable average frame rate, falling back to nominal
// only when average is empty or "0/0" and nominal is <= 120 fps.
func AverageFPS(average, nominal string) (float64, bool) {
	if fps, ok := Rational(average); ok {
		return fps, true
	}
	if average != "" && average != "0/0" {
		return 0, false
	}
	if fb, ok := Rational(nominal); ok && fb <= 120 {
		return fb, true
	}
	return 0, false
}

// TargetFPS returns the downsampled CFR rate (25 for 49..51 fps, else 30) when
// fps exceeds MaxVideoFPS, or (0, false) when frame rate should pass through.
func TargetFPS(fps *float64) (int, bool) {
	if fps == nil || math.IsNaN(*fps) || math.IsInf(*fps, 0) || *fps <= MaxVideoFPS {
		return 0, false
	}
	if *fps >= 49 && *fps <= 51 {
		return 25, true
	}
	return 30, true
}

// DisplaySize computes display width and height after applying SAR and rotation.
func DisplaySize(width, height int, sar string, rotation int) (float64, float64) {
	ratio := 1.0
	if r, ok := Rational(sar); ok {
		ratio = r
	}
	displayWidth := float64(width) * ratio
	if rotation == 90 || rotation == 270 {
		return float64(height), displayWidth
	}
	return displayWidth, float64(height)
}

// ExceedsBox reports whether width x height exceeds the orientation-agnostic
// longSide x shortSide box.
func ExceedsBox(width, height, longSide, shortSide float64) bool {
	return math.Max(width, height) > longSide || math.Min(width, height) > shortSide
}

// TargetSize scales width x height down to fit the output box without upscaling.
// Video outputs preserve orientation and round down to even pixels; WebP images
// allow odd and 1px sides.
func TargetSize(width, height float64, image bool) (int, int) {
	if width <= 0 || height <= 0 || math.IsNaN(width) || math.IsNaN(height) || math.IsInf(width, 0) || math.IsInf(height, 0) {
		return 0, 0
	}
	maxWidth := float64(VideoLongSide)
	maxHeight := float64(VideoShortSide)
	if !image && height > width {
		maxWidth = float64(VideoShortSide)
		maxHeight = float64(VideoLongSide)
	}
	scale := math.Min(1.0, math.Min(maxWidth/width, maxHeight/height))
	step := 2.0
	if image {
		step = 1.0
	}
	w := int(math.Floor((width*scale+1e-8)/step) * step)
	h := int(math.Floor((height*scale+1e-8)/step) * step)
	return w, h
}
