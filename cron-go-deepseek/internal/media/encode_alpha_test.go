package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func alphaTestSource() *Probe {
	return &Probe{
		FormatName:  MatroskaFormat,
		Container:   "webm",
		VCodec:      "vp9",
		Width:       ptrFloat(640),
		Height:      ptrFloat(480),
		FPS:         ptrFloat(25),
		DurationSec: ptrFloat(8),
		Alpha:       true,
		BitrateKbps: ptrFloat(1200),
	}
}

func TestEncodeVariantTransparencyChecks(t *testing.T) {
	directory := t.TempDir()
	input := filepath.Join(directory, "original.webm")
	output := filepath.Join(directory, "encoded.webm")
	if err := os.WriteFile(input, []byte("input bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := alphaTestSource()
	outputProbe := *source
	sourceMinimum := 255
	outputMinimum := 255
	decoded := make([]string, 0)
	runFFmpeg := func(_ context.Context, args []string, options FFmpegOptions) error {
		if options.Output != "" {
			return os.WriteFile(options.Output, []byte("encoded video fixture"), 0o600)
		}
		path := ""
		for index, arg := range args {
			if arg == "-i" && index+1 < len(args) {
				path = args[index+1]
				break
			}
		}
		decoded = append(decoded, path)
		if options.ReadStdout == nil {
			return errors.New("missing stdout reader")
		}
		minimum := outputMinimum
		if path == input {
			minimum = sourceMinimum
		}
		return options.ReadStdout([]byte(fmt.Sprintf("lavfi.signalstats.YMIN=%d\n", minimum)))
	}
	deps := encodeDeps{
		runFFmpeg: runFFmpeg,
		probeWorker: func(context.Context, string, ProbeOptions) (*Probe, error) {
			probe := outputProbe
			return &probe, nil
		},
		readHeaders: func(context.Context, string) (MediaHeaders, error) { return MediaHeaders{}, nil },
		webmCuesAtFront: func(context.Context, string) (bool, error) {
			return true, nil
		},
	}
	encode := func() (*EncodedFile, error) {
		return encodeVariantWith(context.Background(), input, output, source, VariantCopy{Kind: VariantVP9}, deps)
	}

	outputProbe = *source
	outputProbe.Alpha = false
	sourceMinimum = 255
	encoded, err := encode()
	if err != nil {
		t.Fatalf("opaque input with discarded alpha should pass: %v", err)
	}
	if encoded == nil || encoded.Alpha {
		t.Fatalf("encoded = %+v; want alpha false", encoded)
	}
	if len(decoded) != 1 || decoded[0] != input {
		t.Fatalf("decoded = %v; want [%s]", decoded, input)
	}
	decoded = decoded[:0]

	outputProbe = *source
	outputMinimum = 255
	encoded, err = encode()
	if err != nil {
		t.Fatalf("transparent output should pass: %v", err)
	}
	if encoded == nil || !encoded.Alpha {
		t.Fatalf("encoded = %+v; want alpha true", encoded)
	}
	if len(decoded) != 2 || decoded[0] != output || decoded[1] != input {
		t.Fatalf("decoded = %v; want [%s %s]", decoded, output, input)
	}
	decoded = decoded[:0]

	sourceMinimum = 128
	if _, err := encode(); err == nil || !strings.Contains(err.Error(), "lost transparency") {
		t.Fatalf("opaque output from transparent input must fail, got %v", err)
	}
	if len(decoded) != 2 || decoded[0] != output || decoded[1] != input {
		t.Fatalf("decoded = %v; want [%s %s]", decoded, output, input)
	}
	decoded = decoded[:0]

	outputProbe = *source
	outputProbe.Alpha = false
	if _, err := encode(); err == nil || !strings.Contains(err.Error(), "lost transparency") {
		t.Fatalf("discarded alpha from transparent input must fail, got %v", err)
	}
	if len(decoded) != 1 || decoded[0] != input {
		t.Fatalf("decoded = %v; want [%s]", decoded, input)
	}
	decoded = decoded[:0]

	outputProbe = *source
	outputMinimum = 128
	sourceMinimum = 128
	encoded, err = encode()
	if err != nil {
		t.Fatalf("transparent output from transparent input should pass: %v", err)
	}
	if encoded == nil || !encoded.Alpha {
		t.Fatalf("encoded = %+v; want alpha true", encoded)
	}
	if len(decoded) != 1 || decoded[0] != output {
		t.Fatalf("decoded = %v; want [%s]", decoded, output)
	}
}

func TestEncodeVariantAlphaStreamParsingHandlesChunkSplits(t *testing.T) {
	directory := t.TempDir()
	input := filepath.Join(directory, "original.webm")
	output := filepath.Join(directory, "encoded.webm")
	if err := os.WriteFile(input, []byte("input bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := alphaTestSource()
	outputProbe := *source
	chunks := []string{"lavfi.signalstats.YM", "IN=254\nunrelated\n"}
	chunkIndex := 0
	deps := encodeDeps{
		runFFmpeg: func(_ context.Context, _ []string, options FFmpegOptions) error {
			if options.Output != "" {
				return os.WriteFile(options.Output, []byte("encoded video fixture"), 0o600)
			}
			if chunkIndex >= len(chunks) {
				return nil
			}
			chunk := chunks[chunkIndex]
			chunkIndex++
			return options.ReadStdout([]byte(chunk))
		},
		probeWorker: func(context.Context, string, ProbeOptions) (*Probe, error) {
			probe := outputProbe
			return &probe, nil
		},
		readHeaders:     func(context.Context, string) (MediaHeaders, error) { return MediaHeaders{}, nil },
		webmCuesAtFront: func(context.Context, string) (bool, error) { return true, nil },
	}
	encoded, err := encodeVariantWith(context.Background(), input, output, source, VariantCopy{Kind: VariantVP9}, deps)
	if err != nil {
		t.Fatalf("chunk-split YMIN scan failed: %v", err)
	}
	if encoded == nil || !encoded.Alpha {
		t.Fatalf("encoded = %+v", encoded)
	}
}

func TestEncodeVariantFailureCases(t *testing.T) {
	directory := t.TempDir()
	input := filepath.Join(directory, "image.png")
	output := filepath.Join(directory, "out.webp")
	if err := os.WriteFile(input, make([]byte, 100), 0o600); err != nil {
		t.Fatal(err)
	}
	source := &Probe{
		FormatName: "png_pipe",
		Container:  "image",
		VCodec:     "png",
		Width:      ptrFloat(100),
		Height:     ptrFloat(100),
	}
	writeOutput := func(_ context.Context, _ []string, options FFmpegOptions) error {
		return os.WriteFile(options.Output, make([]byte, 50), 0o600)
	}
	probeCalls := 0
	probeResult := &Probe{
		FormatName: "webp_pipe",
		Container:  "image",
		VCodec:     "webp",
		Width:      ptrFloat(100),
		Height:     ptrFloat(100),
	}
	deps := encodeDeps{
		runFFmpeg: writeOutput,
		probeWorker: func(context.Context, string, ProbeOptions) (*Probe, error) {
			probeCalls++
			copy := *probeResult
			return &copy, nil
		},
		readHeaders:     func(context.Context, string) (MediaHeaders, error) { return MediaHeaders{}, nil },
		webmCuesAtFront: func(context.Context, string) (bool, error) { return true, nil },
	}
	encoded, err := encodeVariantWith(context.Background(), input, output, source, VariantCopy{Kind: VariantWebP}, deps)
	if err != nil {
		t.Fatalf("valid webp should encode: %v", err)
	}
	if encoded == nil || encoded.Bytes != 50 || encoded.Width != 100 || encoded.Alpha {
		t.Fatalf("encoded = %+v", encoded)
	}
	if probeCalls != 1 {
		t.Fatalf("probe calls = %d; want 1", probeCalls)
	}

	// Not smaller than input discards before probing.
	probeCalls = 0
	deps.runFFmpeg = func(_ context.Context, _ []string, options FFmpegOptions) error {
		return os.WriteFile(options.Output, make([]byte, 100), 0o600)
	}
	discarded, err := encodeVariantWith(context.Background(), input, output, source, VariantCopy{Kind: VariantWebP}, deps)
	if err != nil || discarded != nil {
		t.Fatalf("discard = %+v, %v; want nil,nil", discarded, err)
	}
	if probeCalls != 0 {
		t.Fatalf("probe calls after discard = %d; want 0", probeCalls)
	}

	// Geometry validation fails when output exceeds the wide bound.
	probeResult.Width = ptrFloat(3000)
	deps.runFFmpeg = writeOutput
	if _, err := encodeVariantWith(context.Background(), input, output, source, VariantCopy{Kind: VariantWebP}, deps); err == nil || !strings.Contains(err.Error(), "geometry") {
		t.Fatalf("oversized webp should fail geometry, got %v", err)
	}

	// Video codec validation failure.
	videoInput := filepath.Join(directory, "in.webm")
	videoOutput := filepath.Join(directory, "out.webm")
	if err := os.WriteFile(videoInput, []byte("input"), 0o600); err != nil {
		t.Fatal(err)
	}
	videoSource := alphaTestSource()
	videoOutputProbe := *videoSource
	videoOutputProbe.VCodec = "h264"
	videoDeps := encodeDeps{
		runFFmpeg: writeOutput,
		probeWorker: func(context.Context, string, ProbeOptions) (*Probe, error) {
			return &videoOutputProbe, nil
		},
		readHeaders:     func(context.Context, string) (MediaHeaders, error) { return MediaHeaders{}, nil },
		webmCuesAtFront: func(context.Context, string) (bool, error) { return true, nil },
	}
	if _, err := encodeVariantWith(context.Background(), videoInput, videoOutput, videoSource, VariantCopy{Kind: VariantVP9}, videoDeps); err == nil || !strings.Contains(err.Error(), "codec") {
		t.Fatalf("wrong codec should fail codec validation, got %v", err)
	}

	// Cancellation before encoding starts does not invoke ffmpeg.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	runCalled := false
	cancelDeps := encodeDeps{
		runFFmpeg: func(context.Context, []string, FFmpegOptions) error {
			runCalled = true
			return nil
		},
		probeWorker:     deps.probeWorker,
		readHeaders:     deps.readHeaders,
		webmCuesAtFront: deps.webmCuesAtFront,
	}
	if _, err := encodeVariantWith(canceled, input, output, source, VariantCopy{Kind: VariantWebP}, cancelDeps); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled encode error = %v; want context.Canceled", err)
	}
	if runCalled {
		t.Fatal("canceled encode must not run ffmpeg")
	}
}

func TestPreserveAnimationTiming(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "animated.webp")
	data := make([]byte, 64)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	probe := &Probe{FrameDurationsMs: []float64{100, 200}}
	offsets := []int64{12, 30}
	actual := []float64{0, 0}
	ok, err := preserveAnimationTiming(context.Background(), path, probe, offsets, actual)
	if err != nil || !ok {
		t.Fatalf("preserveAnimationTiming = %v, %v", ok, err)
	}
	updated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := readUIntLE(updated, 12, 3); got != 100 {
		t.Fatalf("first duration = %d; want 100", got)
	}
	if got := readUIntLE(updated, 30, 3); got != 200 {
		t.Fatalf("second duration = %d; want 200", got)
	}

	if ok, err := preserveAnimationTiming(context.Background(), path, &Probe{FrameDurationsMs: nil}, offsets, actual); err != nil || ok {
		t.Fatalf("nil durations should return false,nil; got %v,%v", ok, err)
	}
	if ok, err := preserveAnimationTiming(context.Background(), path, probe, []int64{12}, actual); err != nil || ok {
		t.Fatalf("offset mismatch should return false,nil; got %v,%v", ok, err)
	}
	allEqual, err := preserveAnimationTiming(context.Background(), path, probe, offsets, []float64{100, 200})
	if err != nil || !allEqual {
		t.Fatalf("already matching timing should return true,nil; got %v,%v", allEqual, err)
	}
}
