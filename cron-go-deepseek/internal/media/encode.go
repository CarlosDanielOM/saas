package media

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type encodeDeps struct {
	runFFmpeg       func(ctx context.Context, args []string, options FFmpegOptions) error
	probeWorker     func(ctx context.Context, path string, options ProbeOptions) (*Probe, error)
	readHeaders     func(ctx context.Context, path string) (MediaHeaders, error)
	webmCuesAtFront func(ctx context.Context, path string) (bool, error)
}

func defaultEncodeDeps() encodeDeps {
	return encodeDeps{
		runFFmpeg:       RunFFmpeg,
		probeWorker:     ProbeWorkerFile,
		readHeaders:     ReadMediaHeaders,
		webmCuesAtFront: WebMCuesAtFront,
	}
}

var yminPattern = regexp.MustCompile(`^lavfi\.signalstats\.YMIN=(\d+)$`)

// hasTransparencyWith runs ffmpeg's alphaextract/signalstats filter chain and
// streams stdout, looking for any YMIN value below 255 (a non-opaque pixel).
func hasTransparencyWith(ctx context.Context, path string, probe *Probe, deps encodeDeps) (bool, error) {
	transparent := false
	tail := ""
	args := append(FFmpegInput(path, probe),
		"-map", "0:V:0", "-an", "-sn", "-dn",
		"-vf", "alphaextract,scale=in_range=full:out_range=full,format=yuv444p,signalstats,metadata=print:key=lavfi.signalstats.YMIN:file=-",
		"-metadata", EncodeMarker, "-threads:v", "1", "-f", "null", "-")
	err := deps.runFFmpeg(ctx, args, FFmpegOptions{
		Timeout: EncodeTimeout(probe.DurationSec),
		ReadStdout: func(chunk []byte) error {
			if transparent {
				return nil
			}
			lines := strings.Split(tail+string(chunk), "\n")
			last := lines[len(lines)-1]
			lines = lines[:len(lines)-1]
			tail = TailUTF8([]byte(last), 256)
			for _, line := range lines {
				match := yminPattern.FindStringSubmatch(line)
				if match == nil {
					continue
				}
				minimum, err := strconv.Atoi(match[1])
				if err == nil && minimum < 255 {
					transparent = true
					break
				}
			}
			return nil
		},
	})
	if err != nil {
		return false, err
	}
	return transparent, nil
}

// preserveAnimationTiming rewrites ANMF frame durations in an encoded WebP
// when FFmpeg's estimated last-frame timing or rounding changed the source
// timeline. It returns false when the frame list cannot be reconciled safely.
func preserveAnimationTiming(ctx context.Context, path string, probe *Probe, offsets []int64, actual []float64) (bool, error) {
	if probe == nil || probe.FrameDurationsMs == nil {
		return false, nil
	}
	time := 0.0
	intended := make([]int, 0, len(probe.FrameDurationsMs))
	for _, delay := range probe.FrameDurationsMs {
		start := jsRound(time)
		time += delay
		intended = append(intended, int(jsRound(time)-start))
	}
	if len(intended) != len(offsets) {
		return false, nil
	}
	for _, milliseconds := range intended {
		if milliseconds < 0 || milliseconds > 0xffffff {
			return false, nil
		}
	}
	allEqual := true
	for index, milliseconds := range intended {
		if index >= len(actual) || float64(milliseconds) != actual[index] {
			allEqual = false
			break
		}
	}
	if allEqual {
		return true, nil
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return false, err
	}
	defer file.Close()
	delay := make([]byte, 3)
	for index, milliseconds := range intended {
		if cause := contextCause(ctx); cause != nil {
			return false, cause
		}
		if index < len(actual) && float64(milliseconds) == actual[index] {
			continue
		}
		value := milliseconds
		delay[0] = byte(value)
		delay[1] = byte(value >> 8)
		delay[2] = byte(value >> 16)
		written, err := file.WriteAt(delay, offsets[index])
		if err != nil {
			return false, err
		}
		if written != 3 {
			return false, errors.New("Could not write WebP frame duration")
		}
	}
	return true, nil
}

func optionalFloatString(value *float64) string {
	if value == nil {
		return "undefined"
	}
	return strconv.FormatFloat(*value, 'g', -1, 64)
}

// VerifyVideoMetrics validates frame rate, duration tolerance, bitrate cap
// and audio allowance for a video variant.
func VerifyVideoMetrics(source, output *Probe, kind VariantKind, remux bool) error {
	if source == nil || output == nil {
		return errors.New("media: nil probe")
	}
	fpsInvalid := false
	if output.FPS == nil {
		fpsInvalid = source.FPS != nil
	} else {
		fpsInvalid = *output.FPS > MaxVideoFPS
	}
	if fpsInvalid {
		return errors.New("Encoded video failed frame rate validation")
	}
	duration := output.DurationSec
	if duration == nil || (source.DurationSec != nil &&
		math.Abs(*duration-*source.DurationSec) > math.Max(0.15, *source.DurationSec*0.02)) {
		return fmt.Errorf("Encoded video duration %s differs from source duration %s",
			optionalFloatString(duration), optionalFloatString(source.DurationSec))
	}
	audio := 0.0
	if output.ACodec != "" {
		if output.AudioBitrateKbps != nil {
			audio = *output.AudioBitrateKbps
		} else if kind == VariantVP9 {
			audio = AudioBitrateKbps["opus"]
		} else {
			audio = AudioBitrateKbps["aac"]
		}
	}
	videoCap, ok := VideoBitrateCapKbps[kind]
	if !ok {
		return fmt.Errorf("media: unsupported video kind %q", kind)
	}
	if remux {
		videoCap = MaxVideoKbps
	}
	allowance := 1.1
	if *duration < 3 {
		allowance = 1.5
	}
	capKbps := videoCap*allowance + audio
	if output.BitrateKbps == nil || *output.BitrateKbps > capKbps {
		return errors.New("Encoded video failed bitrate validation")
	}
	return nil
}

type videoVerification struct {
	Width  float64
	Height float64
	Alpha  bool
}

func verifyVideoWith(ctx context.Context, input, path string, source, output *Probe, copy VariantCopy, deps encodeDeps) (*videoVerification, error) {
	kind := copy.Kind
	if output.Width == nil || output.Height == nil || *output.Width == 0 || *output.Height == 0 ||
		ExceedsBox(*output.Width, *output.Height, VideoLongSide, VideoShortSide) {
		return nil, errors.New("Encoded video exceeds the display size limit")
	}
	definition, ok := VariantFiles[kind]
	if !ok {
		return nil, fmt.Errorf("media: unsupported video kind %q", kind)
	}
	if output.VCodec != definition.Codec {
		return nil, errors.New("Encoded video failed codec validation")
	}
	if err := VerifyVideoMetrics(source, output, kind, copy.Remux); err != nil {
		return nil, err
	}
	indexed := false
	if kind == VariantVP9 {
		if output.Container == "webm" {
			cuesAtFront, err := deps.webmCuesAtFront(ctx, path)
			if err != nil {
				return nil, err
			}
			indexed = cuesAtFront
		}
	} else {
		indexed = output.Container == "mp4" && output.MoovAtEnd != nil && !*output.MoovAtEnd
	}
	if !indexed {
		return nil, errors.New("Encoded video is missing its front index")
	}
	if output.HDR || output.HasDolbyVision {
		return nil, errors.New("Encoded video still carries HDR metadata")
	}
	if source.Alpha {
		needsInputCheck := false
		if !output.Alpha {
			needsInputCheck = true
		} else {
			outputTransparent, err := hasTransparencyWith(ctx, path, output, deps)
			if err != nil {
				return nil, err
			}
			needsInputCheck = !outputTransparent
		}
		if needsInputCheck {
			inputTransparent, err := hasTransparencyWith(ctx, input, source, deps)
			if err != nil {
				return nil, err
			}
			if inputTransparent {
				return nil, errors.New("Encoded video lost transparency")
			}
		}
	}
	return &videoVerification{Width: *output.Width, Height: *output.Height, Alpha: output.Alpha}, nil
}

func optionalIntEqual(left, right *int) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

// EncodeVariant runs the recipe.ts encode, verifies size, probe, geometry,
// codec, bitrate, index, HDR and transparency constraints, and returns nil
// when a WebP copy is not smaller than its input or an animated WebP lost
// frames/timing. It uses RunFFmpeg, ProbeWorkerFile and the header/WebM
// readers by default.
func EncodeVariant(ctx context.Context, input, output string, probe *Probe, copy VariantCopy) (*EncodedFile, error) {
	return encodeVariantWith(ctx, input, output, probe, copy, defaultEncodeDeps())
}

func encodeVariantWith(ctx context.Context, input, output string, probe *Probe, copy VariantCopy, deps encodeDeps) (*EncodedFile, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if cause := contextCause(ctx); cause != nil {
		return nil, cause
	}
	if probe == nil {
		return nil, errors.New("media: nil probe")
	}
	args, err := EncodeArgs(input, output, probe, copy)
	if err != nil {
		return nil, err
	}
	if err := deps.runFFmpeg(ctx, args, FFmpegOptions{Output: output, Timeout: EncodeTimeout(probe.DurationSec)}); err != nil {
		return nil, err
	}
	if cause := contextCause(ctx); cause != nil {
		return nil, cause
	}
	info, err := os.Stat(output)
	if err != nil {
		return nil, err
	}
	bytes := info.Size()
	if bytes == 0 || bytes > MaxOutputBytes {
		return nil, errors.New("Invalid encoded file size")
	}
	if copy.Kind == VariantWebP {
		inputInfo, err := os.Stat(input)
		if err != nil {
			return nil, err
		}
		if bytes >= inputInfo.Size() {
			return nil, nil
		}
	}
	if cause := contextCause(ctx); cause != nil {
		return nil, cause
	}
	outputProbe, err := deps.probeWorker(ctx, output, ProbeOptions{Timeout: 20 * time.Second})
	if err != nil {
		return nil, err
	}
	if outputProbe == nil {
		return nil, errors.New("media: nil output probe")
	}
	if copy.Kind != VariantWebP {
		verified, err := verifyVideoWith(ctx, input, output, probe, outputProbe, copy, deps)
		if err != nil {
			return nil, err
		}
		return &EncodedFile{Bytes: bytes, Width: verified.Width, Height: verified.Height, Alpha: verified.Alpha}, nil
	}
	if outputProbe.VCodec != "webp" || outputProbe.Width == nil || outputProbe.Height == nil ||
		*outputProbe.Width == 0 || *outputProbe.Height == 0 ||
		*outputProbe.Width > VideoLongSide || *outputProbe.Height > VideoShortSide {
		return nil, errors.New("Encoded WebP failed codec or geometry validation")
	}
	if probe.Alpha && !outputProbe.Alpha {
		inputTransparent, err := hasTransparencyWith(ctx, input, probe, deps)
		if err != nil {
			return nil, err
		}
		if inputTransparent {
			return nil, errors.New("Encoded WebP lost transparency")
		}
	}
	if probe.Animated {
		if !outputProbe.Animated || !optionalIntEqual(outputProbe.Frames, probe.Frames) {
			return nil, nil
		}
		headers, err := deps.readHeaders(ctx, output)
		if err != nil {
			return nil, err
		}
		offsets := headers.WebpDurationOffsets
		if offsets == nil {
			offsets = make([]int64, 0)
		}
		durations := headers.FrameDurationsMs
		if durations == nil {
			durations = make([]float64, 0)
		}
		keep, err := preserveAnimationTiming(ctx, output, probe, offsets, durations)
		if err != nil {
			return nil, err
		}
		if !keep {
			return nil, nil
		}
	}
	return &EncodedFile{
		Bytes:  bytes,
		Width:  *outputProbe.Width,
		Height: *outputProbe.Height,
		Alpha:  outputProbe.Alpha,
	}, nil
}
