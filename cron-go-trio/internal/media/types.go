// Package media provides shared media command execution, probing, header and
// index parsing, classification, encode recipes, output verification, VOD clip
// helpers, orphan process cleanup, and host pressure checks for cron workers.
package media

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// MediaOptimizeVersion is the settings version of the encode recipe.
	MediaOptimizeVersion = 1

	ChildMarkerKey = "DIMA_MEDIA_OPTIMIZE_CHILD"
	ChildMarkerVal = "1"
	ChildMarker    = "DIMA_MEDIA_OPTIMIZE_CHILD=1"
	EncodeMarker   = "comment=dima-media-optimize"

	MovFormat      = "mov,mp4,m4a,3gp,3g2,mj2"
	MatroskaFormat = "matroska,webm"

	MaxOutputBytes int64 = 500_000_000
	MaxInputBytes  int64 = 210_000_000

	VideoLongSide                = 1920
	VideoShortSide               = 1080
	MaxInputVideoLongSide        = 3840
	MaxInputVideoShortSide       = 2160
	MaxInputVideoSeconds         = 600.0
	MaxInputImageSide            = 8192
	MaxAnimationFrames           = 1000
	MaxAnimationPixels     int64 = 400_000_000
	MaxVideoFPS                  = 30.5
	MaxVideoKbps                 = 6000.0

	BitrateCapH264       = 5600
	BitrateCapHEVC       = 3800
	BitrateCapVP9        = 3600
	AudioBitrateAACKbps  = 160
	AudioBitrateOpusKbps = 128

	DefaultVODDownloadTimeout = 3 * time.Hour
	DefaultVODCommandTimeout  = 30 * time.Minute
	VODDurationToleranceSec   = 0.5
	ClipClockFontPath         = "/app/clip-clock.ttf"

	PressureInterval          = 5 * time.Second
	SustainedPressureDuration = 15 * time.Second

	defaultMaxStdoutBytes int64 = 2 * 1024 * 1024
	defaultMaxStderrBytes int64 = 64 * 1024
	defaultPollInterval         = 500 * time.Millisecond
)

type VariantKind string

const (
	VariantH264 VariantKind = "h264"
	VariantHEVC VariantKind = "hevc"
	VariantVP9  VariantKind = "vp9"
	VariantWebP VariantKind = "webp"
)

type OptimizeStatus string

const (
	StatusPending OptimizeStatus = "pending"
	StatusRunning OptimizeStatus = "running"
	StatusDone    OptimizeStatus = "done"
	StatusFailed  OptimizeStatus = "failed"
	StatusSkipped OptimizeStatus = "skipped"
)

type OptimizeReason string

const (
	ReasonResolution  OptimizeReason = "resolution"
	ReasonFPS         OptimizeReason = "fps"
	ReasonBitrate     OptimizeReason = "bitrate"
	ReasonCodec       OptimizeReason = "codec"
	ReasonContainer   OptimizeReason = "container"
	ReasonIndex       OptimizeReason = "index"
	ReasonPixelFormat OptimizeReason = "pixel_format"
	ReasonHDR         OptimizeReason = "hdr"
	ReasonAudioCodec  OptimizeReason = "audio_codec"
	ReasonAlpha       OptimizeReason = "alpha"
	ReasonImage       OptimizeReason = "image"
	ReasonTooLarge    OptimizeReason = "too_large"
	ReasonUnsupported OptimizeReason = "unsupported"
	ReasonAudio       OptimizeReason = "audio"
)

type Container string

const (
	ContainerMP4      Container = "mp4"
	ContainerMOV      Container = "mov"
	ContainerWebM     Container = "webm"
	ContainerMatroska Container = "matroska"
	ContainerAVI      Container = "avi"
	ContainerFLV      Container = "flv"
	ContainerASF      Container = "asf"
	ContainerGIF      Container = "gif"
	ContainerAPNG     Container = "apng"
	ContainerImage    Container = "image"
	ContainerOther    Container = "other"
)

type MediaType string

const (
	MediaTypeVideo MediaType = "video"
	MediaTypeAudio MediaType = "audio"
	MediaTypeImage MediaType = "image"
	MediaTypeGIF   MediaType = "gif"
)

type VariantSpec struct {
	Ext      string
	MIMEType string
	Codec    string
}

var variantSpecs = map[VariantKind]VariantSpec{
	VariantH264: {Ext: "mp4", MIMEType: "video/mp4", Codec: "h264"},
	VariantHEVC: {Ext: "mp4", MIMEType: "video/mp4", Codec: "hevc"},
	VariantVP9:  {Ext: "webm", MIMEType: "video/webm", Codec: "vp9"},
	VariantWebP: {Ext: "webp", MIMEType: "image/webp", Codec: "webp"},
}

// VariantFile returns file extension, MIME type, and codec name for a variant kind.
func VariantFile(kind VariantKind) (VariantSpec, bool) {
	spec, ok := variantSpecs[kind]
	return spec, ok
}

var videoBitrateCaps = map[VariantKind]int{
	VariantH264: BitrateCapH264,
	VariantHEVC: BitrateCapHEVC,
	VariantVP9:  BitrateCapVP9,
}

// VideoBitrateCap returns the target video bitrate cap in kbps for a video variant kind.
func VideoBitrateCap(kind VariantKind) (int, bool) {
	capKbps, ok := videoBitrateCaps[kind]
	return capKbps, ok
}

var allowedFormats = []string{
	MovFormat, MatroskaFormat, "avi", "flv", "asf", "gif", "apng",
	"png_pipe", "jpeg_pipe", "bmp_pipe", "tiff_pipe", "webp_pipe", "image2",
}

// AllowedFormats returns a copy of the ffprobe format whitelist.
func AllowedFormats() []string {
	return slices.Clone(allowedFormats)
}

// Probe holds ffprobe and header facts in display terms (after rotation and SAR).
type Probe struct {
	FormatName       string    `bson:"formatName" json:"formatName"`
	Container        Container `bson:"container" json:"container"`
	VCodec           string    `bson:"vcodec,omitempty" json:"vcodec,omitempty"`
	VProfile         string    `bson:"vprofile,omitempty" json:"vprofile,omitempty"`
	PixFmt           string    `bson:"pixFmt,omitempty" json:"pixFmt,omitempty"`
	ACodec           string    `bson:"acodec,omitempty" json:"acodec,omitempty"`
	AProfile         string    `bson:"aprofile,omitempty" json:"aprofile,omitempty"`
	AChannels        int       `bson:"achannels,omitempty" json:"achannels,omitempty"`
	AudioBitrateKbps *float64  `bson:"audioBitrateKbps,omitempty" json:"audioBitrateKbps,omitempty"`
	Width            float64   `bson:"width,omitempty" json:"width,omitempty"`
	Height           float64   `bson:"height,omitempty" json:"height,omitempty"`
	CodedWidth       int       `bson:"codedWidth,omitempty" json:"codedWidth,omitempty"`
	CodedHeight      int       `bson:"codedHeight,omitempty" json:"codedHeight,omitempty"`
	Rotation         int       `bson:"rotation,omitempty" json:"rotation,omitempty"`
	FPS              *float64  `bson:"fps,omitempty" json:"fps,omitempty"`
	BitrateKbps      *float64  `bson:"bitrateKbps,omitempty" json:"bitrateKbps,omitempty"`
	DurationSec      *float64  `bson:"durationSec,omitempty" json:"durationSec,omitempty"`
	MoovAtEnd        *bool     `bson:"moovAtEnd,omitempty" json:"moovAtEnd,omitempty"`
	Alpha            bool      `bson:"alpha,omitempty" json:"alpha,omitempty"`
	HDR              bool      `bson:"hdr,omitempty" json:"hdr,omitempty"`
	ColorTransfer    string    `bson:"colorTransfer,omitempty" json:"colorTransfer,omitempty"`
	ColorPrimaries   string    `bson:"colorPrimaries,omitempty" json:"colorPrimaries,omitempty"`
	ColorSpace       string    `bson:"colorSpace,omitempty" json:"colorSpace,omitempty"`
	HasDolbyVision   bool      `bson:"hasDolbyVision,omitempty" json:"hasDolbyVision,omitempty"`
	FrameDurationsMs []float64 `bson:"frameDurationsMs,omitempty" json:"frameDurationsMs,omitempty"`
	Frames           *int      `bson:"frames,omitempty" json:"frames,omitempty"`
	Animated         bool      `bson:"animated,omitempty" json:"animated,omitempty"`
	ProbedAt         time.Time `bson:"probedAt" json:"probedAt"`
}

// Copy specifies a single variant output to produce.
type Copy struct {
	Kind  VariantKind `bson:"kind" json:"kind"`
	Remux bool        `bson:"remux" json:"remux"`
}

// Plan is the pure classification result for a probed asset.
type Plan struct {
	Status  OptimizeStatus   `bson:"status" json:"status"`
	Reasons []OptimizeReason `bson:"reasons" json:"reasons"`
	Copies  []Copy           `bson:"copies" json:"copies"`
}

// AssetInfo carries asset-level metadata required for classification.
type AssetInfo struct {
	MIMEType  string
	MediaType MediaType
}

// EncodedFile describes a verified output file produced by EncodeVariant.
type EncodedFile struct {
	Bytes  int64   `bson:"bytes" json:"bytes"`
	Width  float64 `bson:"width" json:"width"`
	Height float64 `bson:"height" json:"height"`
	Alpha  bool    `bson:"alpha" json:"alpha"`
}

// ProbeOptions configures a local media file probe.
type ProbeOptions struct {
	Timeout  time.Duration
	MIMEType string
	FileName string
}

type ProbeErrorCode string

const (
	ProbeErrTimeout     ProbeErrorCode = "timeout"
	ProbeErrUnsupported ProbeErrorCode = "unsupported"
	ProbeErrInvalid     ProbeErrorCode = "invalid"
)

// ProbeError represents a terminal classification-level probe failure.
type ProbeError struct {
	Code    ProbeErrorCode
	Message string
	Err     error
}

func (e *ProbeError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func (e *ProbeError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// IsProbeError reports whether err is a *ProbeError with the given code.
func IsProbeError(err error, code ProbeErrorCode) bool {
	var pe *ProbeError
	return errors.As(err, &pe) && pe.Code == code
}

// FFmpegOptions configures a RunFFmpeg execution.
type FFmpegOptions struct {
	Timeout        time.Duration
	OutputPath     string
	MaxOutputBytes int64
	PollInterval   time.Duration
	OnStdout       func([]byte) error
}

var (
	ErrTimeout              = errors.New("media command timed out")
	ErrOutputLimit          = errors.New("ffmpeg output exceeded its byte limit")
	ErrOutputOverflow       = errors.New("command stdout exceeded byte limit")
	ErrInvalidHeader        = errors.New("invalid media header")
	ErrTruncatedHeader      = errors.New("truncated media header")
	ErrVODDownloadFailed    = errors.New("Unable to download the Twitch VOD. Check that it is publicly accessible.")
	ErrInvalidDuration      = errors.New("Could not measure the downloaded VOD")
	ErrClipDurationMismatch = errors.New("Clip preview duration does not match the verified range")
)

type CommandErrorKind string

const (
	ErrKindTimeout        CommandErrorKind = "timeout"
	ErrKindOutputLimit    CommandErrorKind = "output_limit"
	ErrKindOutputOverflow CommandErrorKind = "output_overflow"
	ErrKindExit           CommandErrorKind = "exit"
)

// CommandError describes a bounded failure from an external media command.
type CommandError struct {
	Kind     CommandErrorKind
	Command  string
	Timeout  time.Duration
	ExitCode int
	Signal   string
	Stderr   string
	Err      error
}

func (e *CommandError) Error() string {
	if e == nil {
		return ""
	}
	switch e.Kind {
	case ErrKindTimeout:
		return fmt.Sprintf("%s timed out after %d ms", e.Command, e.Timeout.Milliseconds())
	case ErrKindOutputLimit:
		return ErrOutputLimit.Error()
	case ErrKindOutputOverflow:
		return ErrOutputOverflow.Error()
	case ErrKindExit:
		if e.Signal != "" {
			return fmt.Sprintf("%s exited (%s): %s", e.Command, e.Signal, e.Stderr)
		}
		return fmt.Sprintf("%s exited (%d): %s", e.Command, e.ExitCode, e.Stderr)
	default:
		if e.Err != nil {
			return e.Err.Error()
		}
		return fmt.Sprintf("%s failed", e.Command)
	}
}

func (e *CommandError) Unwrap() error {
	if e == nil {
		return nil
	}
	switch e.Kind {
	case ErrKindTimeout:
		return ErrTimeout
	case ErrKindOutputLimit:
		return ErrOutputLimit
	case ErrKindOutputOverflow:
		return ErrOutputOverflow
	default:
		return e.Err
	}
}

// jsRound matches JavaScript Math.round (half toward +infinity) for finite values.
func jsRound(x float64) int64 {
	return int64(math.Floor(x + 0.5))
}

// trimUTF8Tail returns at most limit trailing bytes from b without splitting a
// leading multibyte UTF-8 rune.
func trimUTF8Tail(b []byte, limit int) []byte {
	if limit <= 0 || len(b) == 0 {
		return nil
	}
	if len(b) <= limit {
		return slices.Clone(b)
	}
	tail := b[len(b)-limit:]
	skip := 0
	for skip < len(tail) && skip < utf8.UTFMax-1 && (tail[skip]&0xC0) == 0x80 {
		skip++
	}
	return slices.Clone(tail[skip:])
}

// tailBuffer retains at most limit trailing bytes, advancing past any orphaned
// leading UTF-8 continuation bytes whenever data is dropped.
type tailBuffer struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func newTailBuffer(limit int) *tailBuffer {
	if limit < 0 {
		limit = 0
	}
	return &tailBuffer{limit: limit}
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(p)
	if t.limit == 0 || n == 0 {
		return n, nil
	}
	if n >= t.limit {
		t.buf = trimUTF8Tail(p, t.limit)
		return n, nil
	}
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.limit {
		t.buf = trimUTF8Tail(t.buf, t.limit)
	}
	return n, nil
}

func (t *tailBuffer) Bytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.buf)
}
