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
)

var signalstatsYMinRe = regexp.MustCompile(`^lavfi\.signalstats\.YMIN=(\d+)$`)

// PreserveAnimationTiming patches WebP ANMF 24-bit integer-millisecond frame
// durations in place so cumulative frame timestamps match the source probe.
// Returns (false, nil) when timing cannot be represented or frame counts differ.
func PreserveAnimationTiming(ctx context.Context, path string, probe Probe, offsets []int64, actual []float64) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if len(probe.FrameDurationsMs) == 0 || len(probe.FrameDurationsMs) != len(offsets) || len(actual) != len(offsets) {
		return false, nil
	}

	intended := make([]int64, len(probe.FrameDurationsMs))
	elapsed := 0.0
	allEqual := true
	for i, delay := range probe.FrameDurationsMs {
		if math.IsNaN(delay) || math.IsInf(delay, 0) {
			return false, nil
		}
		start := jsRound(elapsed)
		elapsed += delay
		ms := jsRound(elapsed) - start
		if ms < 0 || ms > 0xffffff {
			return false, nil
		}
		intended[i] = ms
		if float64(ms) != actual[i] {
			allEqual = false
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

	var delayBytes [3]byte
	for i, off := range offsets {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if float64(intended[i]) == actual[i] {
			continue
		}
		v := uint32(intended[i])
		delayBytes[0] = byte(v)
		delayBytes[1] = byte(v >> 8)
		delayBytes[2] = byte(v >> 16)
		n, werr := file.WriteAt(delayBytes[:], off)
		if werr != nil {
			return false, werr
		}
		if n != 3 {
			return false, errors.New("Could not write WebP frame duration")
		}
	}
	if err := file.Close(); err != nil {
		return false, err
	}
	return true, nil
}

// HasTransparency decodes the video's alpha channel through signalstats and
// reports whether any frame contains a non-opaque pixel (YMIN < 255).
func (t *Toolkit) HasTransparency(ctx context.Context, path string, probe Probe) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	transparent := false
	tail := ""
	checkLine := func(line string) {
		line = strings.TrimSuffix(line, "\r")
		matches := signalstatsYMinRe.FindStringSubmatch(line)
		if len(matches) == 2 {
			if n, err := strconv.Atoi(matches[1]); err == nil && n < 255 {
				transparent = true
			}
		}
	}

	args := append(FFmpegInputArgs(path, probe),
		"-map", "0:V:0", "-an", "-sn", "-dn",
		"-vf", "alphaextract,scale=in_range=full:out_range=full,format=yuv444p,signalstats,metadata=print:key=lavfi.signalstats.YMIN:file=-",
		"-metadata", EncodeMarker, "-threads:v", "1", "-f", "null", "-",
	)
	err := t.RunFFmpeg(ctx, args, FFmpegOptions{
		Timeout: EncodeTimeout(probe.DurationSec),
		OnStdout: func(chunk []byte) error {
			if transparent {
				return nil
			}
			combined := tail + string(chunk)
			lines := strings.Split(combined, "\n")
			last := lines[len(lines)-1]
			tail = string(trimUTF8Tail([]byte(last), 256))
			for _, line := range lines[:len(lines)-1] {
				checkLine(line)
				if transparent {
					break
				}
			}
			return nil
		},
	})
	if err != nil {
		return false, err
	}
	if !transparent && tail != "" {
		checkLine(tail)
	}
	return transparent, nil
}

// VerifyVideoMetrics validates frame rate, duration tolerance, and bitrate cap
// (including short-clip VBV burst allowance and audio budget) for an encoded video.
func VerifyVideoMetrics(source, output Probe, kind VariantKind, remux bool) error {
	capBase, ok := VideoBitrateCap(kind)
	if !ok {
		return fmt.Errorf("unsupported video variant kind: %q", kind)
	}
	// Unknown source fps uses passthrough with no fps filter, so output fps may remain unknown.
	if output.FPS == nil {
		if source.FPS != nil {
			return errors.New("Encoded video failed frame rate validation")
		}
	} else if *output.FPS > MaxVideoFPS {
		return errors.New("Encoded video failed frame rate validation")
	}

	if output.DurationSec == nil {
		return fmt.Errorf("Encoded video duration <nil> differs from source duration %v", formatOptFloat(source.DurationSec))
	}
	duration := *output.DurationSec
	if source.DurationSec != nil {
		tol := math.Max(0.15, *source.DurationSec*0.02)
		if math.Abs(duration-*source.DurationSec) > tol {
			return fmt.Errorf("Encoded video duration %v differs from source duration %v", duration, *source.DurationSec)
		}
	}

	audio := 0.0
	if output.ACodec != "" {
		if output.AudioBitrateKbps != nil {
			audio = *output.AudioBitrateKbps
		} else if kind == VariantVP9 {
			audio = AudioBitrateOpusKbps
		} else {
			audio = AudioBitrateAACKbps
		}
	}
	videoCap := float64(capBase)
	if remux {
		videoCap = MaxVideoKbps
	}
	burst := 1.1
	if duration < 3 {
		burst = 1.5
	}
	capKbps := videoCap*burst + audio
	if output.BitrateKbps == nil || *output.BitrateKbps > capKbps {
		return errors.New("Encoded video failed bitrate validation")
	}
	return nil
}

func formatOptFloat(v *float64) string {
	if v == nil {
		return "<nil>"
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}

// VerifyVideo validates geometry, codec, metrics, front index (Cues / moov),
// SDR color metadata, and transparency preservation for an encoded video file.
func (t *Toolkit) VerifyVideo(ctx context.Context, inputPath, outputPath string, source, output Probe, copySpec Copy) (EncodedFile, error) {
	spec, ok := VariantFile(copySpec.Kind)
	if !ok || copySpec.Kind == VariantWebP {
		return EncodedFile{}, fmt.Errorf("unsupported video variant kind: %q", copySpec.Kind)
	}
	if output.Width <= 0 || output.Height <= 0 || ExceedsBox(output.Width, output.Height, VideoLongSide, VideoShortSide) {
		return EncodedFile{}, errors.New("Encoded video exceeds the display size limit")
	}
	if output.VCodec != spec.Codec {
		return EncodedFile{}, errors.New("Encoded video failed codec validation")
	}
	if err := VerifyVideoMetrics(source, output, copySpec.Kind, copySpec.Remux); err != nil {
		return EncodedFile{}, err
	}

	indexed := false
	if copySpec.Kind == VariantVP9 {
		if output.Container == ContainerWebM {
			cuesFront, err := WebMCuesAtFront(outputPath)
			if err != nil {
				return EncodedFile{}, err
			}
			indexed = cuesFront
		}
	} else {
		indexed = output.Container == ContainerMP4 && output.MoovAtEnd != nil && !*output.MoovAtEnd
	}
	if !indexed {
		return EncodedFile{}, errors.New("Encoded video is missing its front index")
	}
	if output.HDR || output.HasDolbyVision {
		return EncodedFile{}, errors.New("Encoded video still carries HDR metadata")
	}
	if source.Alpha {
		outputTransparent := false
		if output.Alpha {
			okAlpha, err := t.HasTransparency(ctx, outputPath, output)
			if err != nil {
				return EncodedFile{}, err
			}
			outputTransparent = okAlpha
		}
		if !outputTransparent {
			sourceTransparent, err := t.HasTransparency(ctx, inputPath, source)
			if err != nil {
				return EncodedFile{}, err
			}
			if sourceTransparent {
				return EncodedFile{}, errors.New("Encoded video lost transparency")
			}
		}
	}
	return EncodedFile{
		Width:  output.Width,
		Height: output.Height,
		Alpha:  output.Alpha,
	}, nil
}

// EncodeVariant encodes inputPath to outputPath using copySpec, verifies the
// output, and preserves animated WebP frame timing when applicable.
// Returns (nil, nil) when a WebP output is intentionally discarded.
func (t *Toolkit) EncodeVariant(ctx context.Context, inputPath, outputPath string, probe Probe, copySpec Copy) (*EncodedFile, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	args, err := EncodeArgs(inputPath, outputPath, probe, copySpec)
	if err != nil {
		return nil, err
	}
	if err := t.RunFFmpeg(ctx, args, FFmpegOptions{
		OutputPath:     outputPath,
		MaxOutputBytes: MaxOutputBytes,
		Timeout:        EncodeTimeout(probe.DurationSec),
	}); err != nil {
		return nil, err
	}

	outStat, err := os.Stat(outputPath)
	if err != nil {
		return nil, err
	}
	bytes := outStat.Size()
	if bytes <= 0 || bytes > MaxOutputBytes {
		return nil, errors.New("Invalid encoded file size")
	}
	if copySpec.Kind == VariantWebP {
		inStat, err := os.Stat(inputPath)
		if err != nil {
			return nil, err
		}
		if bytes >= inStat.Size() {
			return nil, nil
		}
	}

	outputProbe, err := t.ProbeWorkerFile(ctx, outputPath, ProbeOptions{Timeout: defaultWorkerProbeTimeout})
	if err != nil {
		return nil, err
	}
	if copySpec.Kind != VariantWebP {
		verified, err := t.VerifyVideo(ctx, inputPath, outputPath, probe, outputProbe, copySpec)
		if err != nil {
			return nil, err
		}
		verified.Bytes = bytes
		return &verified, nil
	}

	if outputProbe.VCodec != "webp" || outputProbe.Width <= 0 || outputProbe.Height <= 0 ||
		outputProbe.Width > VideoLongSide || outputProbe.Height > VideoShortSide {
		return nil, errors.New("Encoded WebP failed codec or geometry validation")
	}
	if probe.Alpha && !outputProbe.Alpha {
		sourceTransparent, err := t.HasTransparency(ctx, inputPath, probe)
		if err != nil {
			return nil, err
		}
		if sourceTransparent {
			return nil, errors.New("Encoded WebP lost transparency")
		}
	}
	if probe.Animated {
		if !outputProbe.Animated || outputProbe.Frames == nil || probe.Frames == nil || *outputProbe.Frames != *probe.Frames {
			return nil, nil
		}
		headers, err := ReadMediaHeaders(ctx, outputPath)
		if err != nil {
			return nil, err
		}
		preserved, err := PreserveAnimationTiming(ctx, outputPath, probe, headers.WebPDurationOffsets, headers.FrameDurationsMs)
		if err != nil {
			return nil, err
		}
		if !preserved {
			return nil, nil
		}
	}
	return &EncodedFile{
		Bytes:  bytes,
		Width:  outputProbe.Width,
		Height: outputProbe.Height,
		Alpha:  outputProbe.Alpha,
	}, nil
}
