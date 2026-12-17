# `dimacron/internal/media`

Shared media execution, inspection, classification, recipe, verification, cleanup, orphan tracking, and host-pressure utilities for the `media-optimize` and `vod-clip-recommender` cron workers (ported from `dimabot` at `bb6f4075`).

Process-local only: `New` performs no I/O, starts no processes, and opens no connections. All string handling uses native UTF-8 bytes and runes.

## Constructor & Options

```go
package media

func New(env *core.Env, opts ...Option) *Toolkit

type Option func(*Toolkit)
func WithRunner(r Runner) Option
func WithClock(c core.Clock) Option
func WithProcRoot(root string) Option
func WithEUID(fn func() int) Option
func WithKillFunc(fn func(pid int) error) Option
```

When `env` has `--dry-run`, the default `ExecRunner` returns `core.ErrDryRun` without spawning any external binary.

## Command Execution & Orphan Process Tracking

```go
type CommandSpec struct {
	Name           string
	Args           []string
	Env            []string
	Timeout        time.Duration
	MaxStdoutBytes int64
	TailStdout     bool
	MaxStderrBytes int64
	OutputPath     string
	MaxOutputBytes int64
	PollInterval   time.Duration
	OnStdout       func([]byte) error
}

type CommandResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

type Runner interface {
	Run(ctx context.Context, spec CommandSpec) (CommandResult, error)
}

type CommandErrorKind string
const (
	ErrKindTimeout        CommandErrorKind = "timeout"
	ErrKindOutputLimit    CommandErrorKind = "output_limit"
	ErrKindOutputOverflow CommandErrorKind = "output_overflow"
	ErrKindExit           CommandErrorKind = "exit"
)

type CommandError struct {
	Kind     CommandErrorKind
	Command  string
	Timeout  time.Duration
	ExitCode int
	Signal   string
	Stderr   string
	Err      error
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

type TrackedProcess struct {
	PID       int
	PGID      int
	Command   string
	StartedAt time.Time
}

type ProcessTracker struct{ ... }
func NewProcessTracker() *ProcessTracker
func (pt *ProcessTracker) Active() []TrackedProcess
func (pt *ProcessTracker) KillAll() error

type ExecRunner struct{ ... }
func NewExecRunner(env *core.Env, clock core.Clock, tracker *ProcessTracker) *ExecRunner
func (r *ExecRunner) Run(ctx context.Context, spec CommandSpec) (CommandResult, error)

type FFmpegOptions struct {
	Timeout        time.Duration
	OutputPath     string
	MaxOutputBytes int64
	PollInterval   time.Duration
	OnStdout       func([]byte) error
}

func (t *Toolkit) Runner() Runner
func (t *Toolkit) ActiveProcesses() []TrackedProcess
func (t *Toolkit) KillActiveProcesses() error
func (t *Toolkit) RunFFmpeg(ctx context.Context, args []string, opts FFmpegOptions) error
func EncodeTimeout(durationSec *float64) time.Duration
func MediaChildEnv(base []string) []string
func WithEnvVar(base []string, key, value string) []string
```

`ExecRunner` runs commands without a shell, sets `Setpgid: true`, sends `SIGKILL` to `-pgid` on context cancellation, timeout, output byte overflow, stdout overflow, or `OnStdout` error, and waits for process exit before returning.

## Domain Types & Constants

```go
const (
	MediaOptimizeVersion = 1
	ChildMarkerKey       = "DIMA_MEDIA_OPTIMIZE_CHILD"
	ChildMarkerVal       = "1"
	ChildMarker          = "DIMA_MEDIA_OPTIMIZE_CHILD=1"
	EncodeMarker         = "comment=dima-media-optimize"
	MovFormat            = "mov,mp4,m4a,3gp,3g2,mj2"
	MatroskaFormat       = "matroska,webm"

	MaxOutputBytes int64 = 500_000_000
	MaxInputBytes  int64 = 210_000_000

	VideoLongSide            = 1920
	VideoShortSide           = 1080
	MaxInputVideoLongSide    = 3840
	MaxInputVideoShortSide   = 2160
	MaxInputVideoSeconds     = 600.0
	MaxInputImageSide        = 8192
	MaxAnimationFrames       = 1000
	MaxAnimationPixels int64 = 400_000_000
	MaxVideoFPS              = 30.5
	MaxVideoKbps             = 6000.0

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
)

type VariantKind string // "h264", "hevc", "vp9", "webp"
type OptimizeStatus string // "pending", "running", "done", "failed", "skipped"
type OptimizeReason string // "resolution", "fps", "bitrate", "codec", "container", "index", "pixel_format", "hdr", "audio_codec", "alpha", "image", "too_large", "unsupported", "audio"
type Container string // "mp4", "mov", "webm", "matroska", "avi", "flv", "asf", "gif", "apng", "image", "other"
type MediaType string // "video", "audio", "image", "gif"

type VariantSpec struct {
	Ext      string
	MIMEType string
	Codec    string
}

func VariantFile(kind VariantKind) (VariantSpec, bool)
func VideoBitrateCap(kind VariantKind) (int, bool)
func AllowedFormats() []string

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

type Copy struct {
	Kind  VariantKind `bson:"kind" json:"kind"`
	Remux bool        `bson:"remux" json:"remux"`
}

type Plan struct {
	Status  OptimizeStatus   `bson:"status" json:"status"` // StatusPending or StatusSkipped
	Reasons []OptimizeReason `bson:"reasons" json:"reasons"`
	Copies  []Copy           `bson:"copies" json:"copies"`
}

type AssetInfo struct {
	MIMEType  string
	MediaType MediaType
}

type EncodedFile struct {
	Bytes  int64   `bson:"bytes" json:"bytes"`
	Width  float64 `bson:"width" json:"width"`
	Height float64 `bson:"height" json:"height"`
	Alpha  bool    `bson:"alpha" json:"alpha"`
}

type ProbeOptions struct {
	Timeout  time.Duration // defaults: 10s ProbeMediaFile, 20s ProbeWorkerFile
	MIMEType string
	FileName string
}

type ProbeErrorCode string // "timeout", "unsupported", "invalid"
type ProbeError struct {
	Code    ProbeErrorCode
	Message string
	Err     error
}
func IsProbeError(err error, code ProbeErrorCode) bool
```

## Headers, Index Readers & Probing

```go
type HeaderFacts struct {
	Playlist            bool
	ImageFormat         string    // "", "gif", "png", "webp"
	Width               int
	Height              int
	Alpha               bool
	Animated            bool
	Frames              *int
	FrameDurationsMs    []float64
	WebPDurationOffsets []int64
	ISOBrand            string
	EBMLType            Container
}

func ReadMediaHeaders(ctx context.Context, path string) (HeaderFacts, error)
func MoovAtEnd(path string) (*bool, error)
func WebMCuesAtFront(path string) (bool, error)

func (t *Toolkit) ProbeMediaFile(ctx context.Context, path string, opts ProbeOptions) (Probe, error)
func (t *Toolkit) ProbeWorkerFile(ctx context.Context, path string, opts ProbeOptions) (Probe, error)
```

Runtime `ENOENT`/`EIO` and missing `ffprobe` errors are returned unwrapped (not `*ProbeError`) so worker retry paths handle them; caller context cancellation returns `ctx.Err()`.

## Geometry, Classification & Recipes

```go
func Rational(value string) (float64, bool)
func AverageFPS(average, nominal string) (float64, bool)
func TargetFPS(fps *float64) (int, bool)
func DisplaySize(width, height int, sar string, rotation int) (float64, float64)
func ExceedsBox(width, height, longSide, shortSide float64) bool
func TargetSize(width, height float64, image bool) (int, int)

func CanCopyMP4Audio(probe Probe) bool
func ClassifyMedia(probe Probe, asset AssetInfo) Plan

func FFmpegInputArgs(path string, probe Probe) []string
func EncodeArgs(input, output string, probe Probe, copySpec Copy) ([]string, error)
func VariantKey(s3Key string, kind VariantKind) (string, error)
```

## Encoding, Output Verification & Animation Timing

```go
func PreserveAnimationTiming(ctx context.Context, path string, probe Probe, offsets []int64, actual []float64) (bool, error)
func VerifyVideoMetrics(source, output Probe, kind VariantKind, remux bool) error

func (t *Toolkit) HasTransparency(ctx context.Context, path string, probe Probe) (bool, error)
func (t *Toolkit) VerifyVideo(ctx context.Context, inputPath, outputPath string, source, output Probe, copySpec Copy) (EncodedFile, error)
func (t *Toolkit) EncodeVariant(ctx context.Context, inputPath, outputPath string, probe Probe, copySpec Copy) (*EncodedFile, error)
```

`EncodeVariant` returns `(nil, nil)` when a WebP output is discarded (not smaller than input, frame count mismatch, or timing cannot be preserved), matching `bb6f4075`.

## VOD Clip Helpers

```go
func VODDownloadTimeout(vars core.Vars) time.Duration
func VODCommandTimeout(vars core.Vars) time.Duration
func VODDownloadArgs(vodURL, outputPath string) ([]string, error)
func MediaDurationArgs(filePath string) []string
func SourceRangeArgs(videoPath string, startSec, durationSec float64) ([]string, error)
func ExtractAudioSegmentArgs(videoPath, audioPath string, startSec, durationSec float64) ([]string, error)
func RenderReviewWindowArgs(videoPath, outputPath string, startSec, durationSec float64) ([]string, error)
func CutVideoSegmentArgs(videoPath, outputPath string, startSec, endSec float64) ([]string, error)
func ParseMediaDuration(raw string) (float64, error)
func VerifyClipDuration(actualSec, expectedSec float64) error

func (t *Toolkit) DownloadVOD(ctx context.Context, vodURL, outputPath string, timeout time.Duration) error
func (t *Toolkit) MediaDuration(ctx context.Context, filePath string, timeout time.Duration) (float64, error)
func (t *Toolkit) ExtractAudioSegment(ctx context.Context, videoPath, audioPath string, startSec, durationSec float64, timeout time.Duration) error
func (t *Toolkit) RenderReviewWindow(ctx context.Context, videoPath, outputPath string, startSec, durationSec float64, timeout time.Duration) error
func (t *Toolkit) CutVideoSegment(ctx context.Context, videoPath, outputPath string, startSec, endSec float64, timeout time.Duration) error
```

## Host Pressure, Orphan Cleanup & Work Directories

```go
type HostPressure struct {
	Load         float64
	AvailableMiB float64
}

func ParseHostPressure(loadavg, meminfo string) (HostPressure, error)
func ReadHostPressureFrom(procRoot string) (HostPressure, error)
func CanStartEncode(p HostPressure) bool
func ShouldStopEncode(p HostPressure) bool

type PressureTracker struct{ ... }
func NewPressureTracker(sustained time.Duration) *PressureTracker
func (pt *PressureTracker) Record(now time.Time, p HostPressure) bool
func (pt *PressureTracker) Reset()

type OrphanScanOptions struct {
	ProcRoot     string
	EUID         int
	SelfPID      int
	Commands     []string // default: ["ffmpeg", "ffprobe", "nice"]
	EnvMarker    string   // default: ChildMarker
	LegacyMarker string   // default: EncodeMarker (checked on ffmpeg -metadata)
	Kill         func(pid int) error
}

func StopOrphanProcesses(opts OrphanScanOptions) (int, error)
func (t *Toolkit) ReadHostPressure() (HostPressure, error)
func (t *Toolkit) StopOrphanMediaProcesses() error
func (t *Toolkit) StopOrphanProcesses(opts OrphanScanOptions) (int, error)

func DefaultMediaOptimizeWorkDir() string
func VODWorkDir(id string) (string, error)
func PrepareWorkDirectory(directory string) error
func CreateJobDir(parent string) (string, error)
func CleanupWorkDir(directory string) error
func CleanupFile(path string) error
```
