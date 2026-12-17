package mediaoptimize

import (
	"dimacron/internal/doc"
	"dimacron/internal/media"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// The API reads this Mixed document directly. Preserve explicit false/zero
// facts and BSON int32 for integral JS numbers, doubles for fractional ones.
func probeDocument(p media.Probe) bson.M {
	m := bson.M{"formatName": p.FormatName, "container": string(p.Container), "alpha": p.Alpha, "animated": p.Animated, "probedAt": p.ProbedAt}
	for key, value := range map[string]string{
		"vcodec": p.VCodec, "vprofile": p.VProfile, "pixFmt": p.PixFmt, "acodec": p.ACodec, "aprofile": p.AProfile,
		"colorTransfer": p.ColorTransfer, "colorPrimaries": p.ColorPrimaries, "colorSpace": p.ColorSpace,
	} {
		if value != "" {
			m[key] = value
		}
	}
	for key, value := range map[string]float64{
		"width": p.Width, "height": p.Height, "codedWidth": float64(p.CodedWidth), "codedHeight": float64(p.CodedHeight), "achannels": float64(p.AChannels),
	} {
		if value > 0 {
			m[key] = doc.NumberValue(value)
		}
	}
	for key, value := range map[string]*float64{
		"audioBitrateKbps": p.AudioBitrateKbps, "fps": p.FPS, "bitrateKbps": p.BitrateKbps, "durationSec": p.DurationSec,
	} {
		if value != nil {
			m[key] = doc.NumberValue(*value)
		}
	}
	if p.Frames != nil {
		m["frames"] = doc.NumberValue(float64(*p.Frames))
	}
	if p.MoovAtEnd != nil {
		m["moovAtEnd"] = *p.MoovAtEnd
	}
	if p.FrameDurationsMs != nil {
		durations := make(bson.A, len(p.FrameDurationsMs))
		for i, ms := range p.FrameDurationsMs {
			durations[i] = doc.NumberValue(ms)
		}
		m["frameDurationsMs"] = durations
	}
	// Header-only probes never ran ffprobe and do not report video metadata.
	if p.CodedWidth != 0 || p.CodedHeight != 0 || p.ACodec != "" {
		m["rotation"] = p.Rotation
		m["hdr"] = p.HDR
		m["hasDolbyVision"] = p.HasDolbyVision
	}
	return m
}
