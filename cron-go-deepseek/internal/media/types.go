package media

import "time"

// MediaOptimizeVersion is the settings version of the encode recipe.
const MediaOptimizeVersion = 1

// VariantKind is one optimized output format.
type VariantKind string

const (
	VariantH264 VariantKind = "h264"
	VariantHEVC VariantKind = "hevc"
	VariantVP9  VariantKind = "vp9"
	VariantWebP VariantKind = "webp"
)

// MediaOptimizeReason explains why a media asset needs optimization or was
// skipped.
type MediaOptimizeReason string

const (
	ReasonResolution  MediaOptimizeReason = "resolution"
	ReasonFPS         MediaOptimizeReason = "fps"
	ReasonBitrate     MediaOptimizeReason = "bitrate"
	ReasonCodec       MediaOptimizeReason = "codec"
	ReasonContainer   MediaOptimizeReason = "container"
	ReasonIndex       MediaOptimizeReason = "index"
	ReasonPixelFormat MediaOptimizeReason = "pixel_format"
	ReasonHDR         MediaOptimizeReason = "hdr"
	ReasonAudioCodec  MediaOptimizeReason = "audio_codec"
	ReasonAlpha       MediaOptimizeReason = "alpha"
	ReasonImage       MediaOptimizeReason = "image"
	ReasonTooLarge    MediaOptimizeReason = "too_large"
	ReasonUnsupported MediaOptimizeReason = "unsupported"
	ReasonAudio       MediaOptimizeReason = "audio"
)

// VariantCopy is one planned output copy from ClassifyMedia / EncodeArgs.
type VariantCopy struct {
	Kind  VariantKind `json:"kind" bson:"kind"`
	Remux bool        `json:"remux" bson:"remux"`
}

// MediaOptimizePlan is the pure classification result for an asset.
type MediaOptimizePlan struct {
	// Status is "pending" when at least one copy should be made, else "skipped".
	Status  string                `json:"status"`
	Reasons []MediaOptimizeReason `json:"reasons"`
	Copies  []VariantCopy         `json:"copies"`
}

// Probe holds ffprobe facts in display terms (after rotation and SAR), or the
// header-only facts fast path used for animated WebP and oversized images.
// Optional pointer fields preserve the "undefined" state of the TypeScript
// MediaProbe contract (notably MoovAtEnd, FPS, DurationSec and dimensions).
type Probe struct {
	FormatName       string    `json:"formatName" bson:"formatName"`
	Container        string    `json:"container" bson:"container"`
	VCodec           string    `json:"vcodec,omitempty" bson:"vcodec,omitempty"`
	VProfile         string    `json:"vprofile,omitempty" bson:"vprofile,omitempty"`
	PixFmt           string    `json:"pixFmt,omitempty" bson:"pixFmt,omitempty"`
	ACodec           string    `json:"acodec,omitempty" bson:"acodec,omitempty"`
	AProfile         string    `json:"aprofile,omitempty" bson:"aprofile,omitempty"`
	AChannels        *int      `json:"achannels,omitempty" bson:"achannels,omitempty"`
	AudioBitrateKbps *float64  `json:"audioBitrateKbps,omitempty" bson:"audioBitrateKbps,omitempty"`
	Width            *float64  `json:"width,omitempty" bson:"width,omitempty"`   // display width
	Height           *float64  `json:"height,omitempty" bson:"height,omitempty"` // display height
	CodedWidth       *float64  `json:"codedWidth,omitempty" bson:"codedWidth,omitempty"`
	CodedHeight      *float64  `json:"codedHeight,omitempty" bson:"codedHeight,omitempty"`
	Rotation         *float64  `json:"rotation,omitempty" bson:"rotation,omitempty"` // 0, 90, 180, 270
	FPS              *float64  `json:"fps,omitempty" bson:"fps,omitempty"`           // average frame rate used for the limit check
	BitrateKbps      *float64  `json:"bitrateKbps,omitempty" bson:"bitrateKbps,omitempty"`
	DurationSec      *float64  `json:"durationSec,omitempty" bson:"durationSec,omitempty"`
	MoovAtEnd        *bool     `json:"moovAtEnd,omitempty" bson:"moovAtEnd,omitempty"` // MP4/MOV only, from the box reader
	Alpha            bool      `json:"alpha,omitempty" bson:"alpha,omitempty"`
	HDR              bool      `json:"hdr,omitempty" bson:"hdr,omitempty"`
	ColorTransfer    string    `json:"colorTransfer,omitempty" bson:"colorTransfer,omitempty"`
	ColorPrimaries   string    `json:"colorPrimaries,omitempty" bson:"colorPrimaries,omitempty"`
	ColorSpace       string    `json:"colorSpace,omitempty" bson:"colorSpace,omitempty"`
	HasDolbyVision   bool      `json:"hasDolbyVision,omitempty" bson:"hasDolbyVision,omitempty"`
	FrameDurationsMs []float64 `json:"frameDurationsMs,omitempty" bson:"frameDurationsMs,omitempty"`
	Frames           *int      `json:"frames,omitempty" bson:"frames,omitempty"`
	Animated         bool      `json:"animated,omitempty" bson:"animated,omitempty"`
	ProbedAt         time.Time `json:"probedAt" bson:"probedAt"`
}

// EncodedFile is the validated output of EncodeVariant.
type EncodedFile struct {
	Bytes  int64   `json:"bytes" bson:"bytes"`
	Width  float64 `json:"width" bson:"width"`
	Height float64 `json:"height" bson:"height"`
	Alpha  bool    `json:"alpha" bson:"alpha"`
}

// ProbeErrorCode is the MediaProbeError category used by the worker retry and
// skip decisions: timeout is retried, unsupported/invalid are skipped.
type ProbeErrorCode string

const (
	ProbeErrorTimeout     ProbeErrorCode = "timeout"
	ProbeErrorUnsupported ProbeErrorCode = "unsupported"
	ProbeErrorInvalid     ProbeErrorCode = "invalid"
)

// MediaProbeError mirrors MediaProbeError from probe.ts.
type MediaProbeError struct {
	Code    ProbeErrorCode
	Message string
}

func (e *MediaProbeError) Error() string { return e.Message }

// MediaHeaders holds the container facts read from a local file header.
// Pointer fields distinguish absent facts from false/zero values.
type MediaHeaders struct {
	Playlist            bool
	ImageFormat         string // "gif", "png", "webp" or ""
	Width               *int
	Height              *int
	Alpha               *bool
	Animated            *bool
	Frames              *int
	FrameDurationsMs    []float64
	WebpDurationOffsets []int64 // byte offsets of WebP ANMF durations
	ISOBrand            string
	EBMLType            string // "webm" or "matroska"
}
