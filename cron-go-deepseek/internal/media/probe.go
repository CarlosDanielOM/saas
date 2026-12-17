package media

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// MOVFormat is the ffprobe format_name for the ISO BMFF demuxer.
const MOVFormat = "mov,mp4,m4a,3gp,3g2,mj2"

const MatroskaFormat = "matroska,webm"

var supportedFormats = []string{
	MOVFormat, MatroskaFormat, "avi", "flv", "asf", "gif", "apng",
	"png_pipe", "jpeg_pipe", "bmp_pipe", "tiff_pipe", "webp_pipe", "image2",
}

var supportedFormatSet = func() map[string]struct{} {
	set := make(map[string]struct{}, len(supportedFormats))
	for _, format := range supportedFormats {
		set[format] = struct{}{}
	}
	return set
}()

const probeShowEntries = "format=format_name,duration,bit_rate,size:format_tags=major_brand:" +
	"stream=codec_type,codec_name,profile,pix_fmt,width,height,sample_aspect_ratio,channels,bit_rate,avg_frame_rate,r_frame_rate,duration,nb_frames,color_transfer,color_primaries,color_space:" +
	"stream_disposition=attached_pic:stream_tags=rotate,alpha_mode:stream_side_data=rotation,side_data_type"

// ProbeOptions mirrors ProbeOptions from probe.ts. Timeout is the hard
// ffprobe/header-read timeout (API upload uses 10s, worker uses 20s); zero
// relies on the caller's context deadline.
type ProbeOptions struct {
	Timeout  time.Duration
	MimeType string
	FileName string
}

type probeRunFunc func(ctx context.Context, name string, args []string, env []string) ([]byte, error)

type probeRuntime struct {
	run probeRunFunc
	now func() time.Time
}

func defaultProbeRuntime() probeRuntime {
	return probeRuntime{
		run: func(ctx context.Context, name string, args []string, env []string) ([]byte, error) {
			stdout, _, err := runCommand(ctx, commandOptions{
				name:        name,
				args:        args,
				env:         env,
				stdoutLimit: DefaultMaxCommandOutputBytes,
				stderrLimit: DefaultMaxCommandOutputBytes,
			})
			return stdout, err
		},
		now: func() time.Time { return time.Now().UTC() },
	}
}

// ProbeMediaFile safely probes a local upload temp file using the file,pipe
// protocol whitelist (API upload probe path).
func ProbeMediaFile(ctx context.Context, path string, options ProbeOptions) (*Probe, error) {
	return probeWith(ctx, path, options, "file,pipe", false, defaultProbeRuntime())
}

// ProbeWorkerFile safely probes a worker-downloaded local file using only the
// file protocol and adds the media child environment marker for orphan
// cleanup.
func ProbeWorkerFile(ctx context.Context, path string, options ProbeOptions) (*Probe, error) {
	return probeWith(ctx, path, options, "file", true, defaultProbeRuntime())
}

func probeWith(ctx context.Context, path string, options ProbeOptions, protocols string, worker bool, runtime probeRuntime) (*Probe, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx := ctx
	var cancel context.CancelFunc
	if options.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, options.Timeout)
		defer cancel()
	}
	result, err := probeInner(runCtx, path, options, protocols, worker, runtime)
	if err == nil {
		return result, nil
	}
	if cause := contextCause(ctx); cause != nil {
		return nil, cause
	}
	if runCtx.Err() != nil {
		return nil, &MediaProbeError{Code: ProbeErrorTimeout, Message: "Media probe timed out"}
	}
	var probeErr *MediaProbeError
	if errors.As(err, &probeErr) {
		return nil, probeErr
	}
	var commandErr *CommandError
	if errors.As(err, &commandErr) && strings.Contains(strings.ToLower(string(commandErr.Stderr)), "not on whitelist") {
		return nil, &MediaProbeError{Code: ProbeErrorUnsupported, Message: "Unsupported media container"}
	}
	if isRuntimeMediaError(err) {
		return nil, err
	}
	return nil, &MediaProbeError{Code: ProbeErrorInvalid, Message: "Could not read the media file"}
}

func isRuntimeMediaError(err error) bool {
	return errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, syscall.ENOENT) ||
		errors.Is(err, syscall.EIO) ||
		errors.Is(err, exec.ErrNotFound)
}

func isSVG(mimeType, fileName string) bool {
	if strings.ToLower(mimeType) == "image/svg+xml" {
		return true
	}
	lower := strings.ToLower(fileName)
	return strings.HasSuffix(lower, ".svg") || strings.HasSuffix(lower, ".svgz")
}

func probeInner(ctx context.Context, path string, options ProbeOptions, protocols string, worker bool, runtime probeRuntime) (*Probe, error) {
	if cause := contextCause(ctx); cause != nil {
		return nil, cause
	}
	if isSVG(options.MimeType, options.FileName) {
		return nil, &MediaProbeError{Code: ProbeErrorUnsupported, Message: "SVG has no optimized copy"}
	}
	input, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	headers, err := ReadMediaHeaders(ctx, input)
	if err != nil {
		return nil, err
	}
	if headers.Playlist {
		return nil, &MediaProbeError{Code: ProbeErrorUnsupported, Message: "Playlists are not supported"}
	}
	width := headerFloat(headers.Width)
	height := headerFloat(headers.Height)
	animated := headers.Animated != nil && *headers.Animated
	var animationDuration *float64
	if animated {
		total := 0.0
		for _, milliseconds := range headers.FrameDurationsMs {
			total += milliseconds / 1000
		}
		if total > 0 && !math.IsNaN(total) && !math.IsInf(total, 0) {
			animationDuration = &total
		}
	}
	if (headers.ImageFormat == "webp" && animated) || (width != nil && height != nil && *width != 0 && *height != 0 &&
		(*width > MaxInputImageSide || *height > MaxInputImageSide ||
			(headers.Frames != nil && float64(*headers.Frames) > MaxAnimationFrames) ||
			(animated && *width**height*float64(framesValue(headers.Frames)) > MaxAnimationPixels))) {
		headerContainer := "image"
		if headers.ImageFormat == "gif" {
			headerContainer = "gif"
		} else if headers.ImageFormat == "png" && animated {
			headerContainer = "apng"
		}
		headerFormat := headerContainer
		if headers.ImageFormat == "webp" {
			headerFormat = "webp_pipe"
		} else if headerContainer == "image" {
			headerFormat = "png_pipe"
		}
		return &Probe{
			FormatName:       headerFormat,
			Container:        headerContainer,
			VCodec:           headers.ImageFormat,
			Width:            width,
			Height:           height,
			Alpha:            headers.Alpha != nil && *headers.Alpha,
			Animated:         animated,
			Frames:           headers.Frames,
			DurationSec:      animationDuration,
			FrameDurationsMs: headers.FrameDurationsMs,
			ProbedAt:         runtime.now(),
		}, nil
	}

	args := []string{
		"-v", "error",
		"-protocol_whitelist", protocols,
		"-format_whitelist", strings.Join(supportedFormats, ","),
		"-enable_drefs", "0",
		"-threads", "4",
		"-max_streams", "64",
		"-max_pixels", strconv.Itoa(MaxInputImageSide * MaxInputImageSide),
		"-show_entries", probeShowEntries,
		"-of", "json",
		"-i", input,
	}
	var env []string
	if worker {
		env = MediaChildEnvironment()
	}
	stdout, err := runtime.run(ctx, "ffprobe", args, env)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Streams []map[string]any `json:"streams"`
		Format  map[string]any   `json:"format"`
	}
	if err := json.Unmarshal(stdout, &payload); err != nil {
		return nil, err
	}
	formatName := stringValue(payload.Format["format_name"])
	if _, ok := supportedFormatSet[formatName]; !ok {
		return nil, &MediaProbeError{Code: ProbeErrorUnsupported, Message: "Unsupported media container"}
	}
	var video, audio map[string]any
	for _, stream := range payload.Streams {
		codecType := stringValue(stream["codec_type"])
		if codecType == "video" && !isAttachedPic(stream) && video == nil {
			video = stream
		} else if codecType == "audio" && audio == nil {
			audio = stream
		}
	}
	if video == nil && audio == nil {
		return nil, &MediaProbeError{Code: ProbeErrorInvalid, Message: "No playable stream"}
	}
	codedWidth := positiveAnyField(video, "width")
	if codedWidth == nil {
		codedWidth = width
	}
	codedHeight := positiveAnyField(video, "height")
	if codedHeight == nil {
		codedHeight = height
	}
	rawRotation := 0.0
	rotationFound := false
	for _, item := range sliceOfMaps(video["side_data_list"]) {
		if value, ok := item["rotation"].(float64); ok && !math.IsNaN(value) && !math.IsInf(value, 0) {
			rawRotation = value
			rotationFound = true
			break
		}
	}
	if !rotationFound {
		if tag, ok := tagValue(video["tags"], "rotate"); ok {
			rawRotation = jsNumber(tag)
		}
	}
	rotation := 0
	if !math.IsNaN(rawRotation) && !math.IsInf(rawRotation, 0) {
		rounded := int(jsRound(rawRotation/90.0)) * 90
		rotation = ((rounded % 360) + 360) % 360
	}
	var displayWidth, displayHeight *float64
	if codedWidth != nil && codedHeight != nil && *codedWidth != 0 && *codedHeight != 0 {
		w, h := DisplaySize(*codedWidth, *codedHeight, stringValue(video["sample_aspect_ratio"]), rotation)
		displayWidth = &w
		displayHeight = &h
	}
	durationSec := animationDuration
	if durationSec == nil && formatName != "apng" && headers.ImageFormat == "" {
		durationSec = positiveAny(payload.Format["duration"])
		if durationSec == nil {
			durationSec = positiveAny(video["duration"])
		}
	}
	transfer := stringValue(video["color_transfer"])
	pixFmt := stringValue(video["pix_fmt"])
	alpha := (headers.Alpha != nil && *headers.Alpha) ||
		tagIsAlphaMode(video["tags"]) ||
		hasAlphaPixFmt(pixFmt)
	hasDolbyVision := false
	for _, item := range sliceOfMaps(video["side_data_list"]) {
		if strings.Contains(stringValue(item["side_data_type"]), "DOVI") {
			hasDolbyVision = true
			break
		}
	}
	var audioBitrateKbps *float64
	if bitrate := positiveAnyField(audio, "bit_rate"); bitrate != nil {
		value := *bitrate / 1000
		audioBitrateKbps = &value
	}
	var achannels *int
	if channels := positiveAnyField(audio, "channels"); channels != nil {
		value := int(*channels)
		achannels = &value
	}
	var fps *float64
	if value, ok := AverageFPS(stringValue(video["avg_frame_rate"]), stringValue(video["r_frame_rate"])); ok {
		fps = &value
	}
	var bitrateKbps *float64
	if bitrate := positiveAnyField(payload.Format, "bit_rate"); bitrate != nil {
		value := *bitrate / 1000
		if value != 0 && !math.IsNaN(value) && !math.IsInf(value, 0) {
			bitrateKbps = &value
		}
	} else {
		value := math.NaN()
		if durationSec != nil && *durationSec != 0 {
			if sizeValue, ok := jsNumberValue(payload.Format["size"]); ok && !math.IsNaN(sizeValue) {
				value = sizeValue * 8 / *durationSec
			}
		}
		value /= 1000
		if !math.IsNaN(value) && !math.IsInf(value, 0) && value != 0 {
			bitrateKbps = &value
		}
	}
	frames := headers.Frames
	if frames == nil {
		if nbFrames := positiveAnyField(video, "nb_frames"); nbFrames != nil {
			value := int(*nbFrames)
			frames = &value
		}
	}
	rotationValue := float64(rotation)
	result := &Probe{
		FormatName:       formatName,
		Container:        containerFor(formatName, headers, payload.Format, options),
		VCodec:           stringValue(video["codec_name"]),
		VProfile:         stringValue(video["profile"]),
		PixFmt:           pixFmt,
		ACodec:           stringValue(audio["codec_name"]),
		AProfile:         stringValue(audio["profile"]),
		AChannels:        achannels,
		AudioBitrateKbps: audioBitrateKbps,
		Width:            displayWidth,
		Height:           displayHeight,
		CodedWidth:       codedWidth,
		CodedHeight:      codedHeight,
		Rotation:         &rotationValue,
		FPS:              fps,
		BitrateKbps:      bitrateKbps,
		DurationSec:      durationSec,
		Alpha:            alpha,
		HDR:              transfer == "smpte2084" || transfer == "arib-std-b67",
		ColorTransfer:    transfer,
		ColorPrimaries:   stringValue(video["color_primaries"]),
		ColorSpace:       stringValue(video["color_space"]),
		HasDolbyVision:   hasDolbyVision,
		FrameDurationsMs: headers.FrameDurationsMs,
		Frames:           frames,
		Animated:         animated,
		ProbedAt:         runtime.now(),
	}
	if formatName == MOVFormat {
		moov, err := MoovAtEnd(ctx, input)
		if err != nil {
			return nil, err
		}
		result.MoovAtEnd = moov
	}
	return result, nil
}

func headerFloat(value *int) *float64 {
	if value == nil {
		return nil
	}
	v := float64(*value)
	return &v
}

func framesValue(frames *int) int {
	if frames == nil {
		return 0
	}
	return *frames
}

func jsRound(value float64) float64 {
	return math.Floor(value + 0.5)
}

func containerFor(formatName string, headers MediaHeaders, format map[string]any, options ProbeOptions) string {
	if formatName == MOVFormat {
		brand := ""
		if headers.ISOBrand != "" {
			brand = strings.TrimSpace(headers.ISOBrand)
		} else if tag, ok := tagValue(format["tags"], "major_brand"); ok {
			brand = strings.TrimSpace(tag)
		}
		if brand == "qt" || (brand == "" && (strings.HasSuffix(strings.ToLower(options.FileName), ".mov") ||
			strings.EqualFold(options.MimeType, "video/quicktime") || strings.EqualFold(options.MimeType, "video/mov"))) {
			return "mov"
		}
		lower := strings.ToLower(brand)
		if brand != "" && (strings.HasPrefix(lower, "3g") || strings.HasPrefix(lower, "mj") || strings.HasPrefix(lower, "m4a")) {
			return "other"
		}
		return "mp4"
	}
	if formatName == MatroskaFormat {
		if headers.EBMLType != "" {
			return headers.EBMLType
		}
		return "matroska"
	}
	switch formatName {
	case "avi", "flv", "asf", "gif", "apng":
		return formatName
	default:
		return "image"
	}
}

func valueOf(m map[string]any, key string) any {
	if m == nil {
		return nil
	}
	return m[key]
}

func stringValue(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func jsNumberValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case nil:
		return math.NaN(), false
	case float64:
		return typed, true
	case string:
		return jsNumber(typed), true
	case bool:
		if typed {
			return 1, true
		}
		return 0, true
	default:
		return math.NaN(), false
	}
}

func positiveNumber(value float64) *float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
		return nil
	}
	return &value
}

func positiveAny(value any) *float64 {
	if value == nil {
		return nil
	}
	number, ok := jsNumberValue(value)
	if !ok {
		return nil
	}
	return positiveNumber(number)
}

func positiveAnyField(m map[string]any, key string) *float64 {
	return positiveAny(valueOf(m, key))
}

func tagValue(tags any, name string) (string, bool) {
	tagMap, ok := tags.(map[string]any)
	if !ok {
		return "", false
	}
	for key, value := range tagMap {
		if strings.EqualFold(key, name) {
			text, ok := value.(string)
			if !ok {
				return "", false
			}
			return text, true
		}
	}
	return "", false
}

func tagIsAlphaMode(tags any) bool {
	value, ok := tagValue(tags, "alpha_mode")
	return ok && value == "1"
}

func hasAlphaPixFmt(pixFmt string) bool {
	for _, prefix := range []string{"yuva", "rgba", "argb", "abgr", "bgra", "ya", "gbrap", "ayuv", "vuya"} {
		if strings.HasPrefix(pixFmt, prefix) {
			return true
		}
	}
	return false
}

func isAttachedPic(stream map[string]any) bool {
	disposition, ok := stream["disposition"].(map[string]any)
	if !ok {
		return false
	}
	value, ok := disposition["attached_pic"]
	if !ok || value == nil {
		return false
	}
	switch typed := value.(type) {
	case float64:
		return typed != 0 && !math.IsNaN(typed)
	case bool:
		return typed
	case string:
		return typed != "" && typed != "0"
	default:
		return false
	}
}

func sliceOfMaps(value any) []map[string]any {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
