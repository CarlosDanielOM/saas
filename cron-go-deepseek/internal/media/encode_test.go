package media

import (
	"strings"
	"testing"
)

func metricsSource() *Probe {
	return &Probe{
		FormatName:  MOVFormat,
		Container:   "mov",
		Width:       ptrFloat(640),
		Height:      ptrFloat(480),
		FPS:         ptrFloat(25),
		DurationSec: ptrFloat(8),
	}
}

func metricsOutput(source *Probe, duration *float64, bitrate *float64) *Probe {
	output := *source
	output.VCodec = "h264"
	output.DurationSec = duration
	output.BitrateKbps = bitrate
	return &output
}

func TestVerifyVideoMetricsFrameRate(t *testing.T) {
	source := metricsSource()
	fps, ok := AverageFPS("0/0", "600/1")
	if ok {
		t.Fatalf("AverageFPS 0/0 with 600/1 unexpectedly returned %v", fps)
	}
	phone := *source
	phone.FPS = nil
	output := metricsOutput(source, ptrFloat(8), ptrFloat(3000))
	output.FPS = nil
	if err := VerifyVideoMetrics(&phone, output, VariantH264, false); err != nil {
		t.Fatalf("phone VFR output should pass: %v", err)
	}
	if err := VerifyVideoMetrics(source, output, VariantH264, false); err == nil || !strings.Contains(err.Error(), "frame rate") {
		t.Fatalf("missing fps must fail for known source fps, got %v", err)
	}
	output.FPS = ptrFloat(31)
	if err := VerifyVideoMetrics(&phone, output, VariantH264, false); err == nil || !strings.Contains(err.Error(), "frame rate") {
		t.Fatalf("fps 31 must fail: %v", err)
	}
}

func TestVerifyVideoMetricsDurationTolerance(t *testing.T) {
	source := metricsSource()
	source.DurationSec = ptrFloat(1)
	if err := VerifyVideoMetrics(source, metricsOutput(source, ptrFloat(1.14), ptrFloat(3000)), VariantH264, false); err != nil {
		t.Fatalf("1.14 vs 1 should pass: %v", err)
	}
	if err := VerifyVideoMetrics(source, metricsOutput(source, ptrFloat(1.16), ptrFloat(3000)), VariantH264, false); err == nil || !strings.Contains(err.Error(), "duration") {
		t.Fatalf("1.16 vs 1 should fail duration: %v", err)
	}
	long := metricsSource()
	long.DurationSec = ptrFloat(60)
	if err := VerifyVideoMetrics(long, metricsOutput(long, ptrFloat(61), ptrFloat(3000)), VariantH264, false); err != nil {
		t.Fatalf("61 vs 60 should pass: %v", err)
	}
	if err := VerifyVideoMetrics(long, metricsOutput(long, ptrFloat(62), ptrFloat(3000)), VariantH264, false); err == nil || !strings.Contains(err.Error(), "duration") {
		t.Fatalf("62 vs 60 should fail duration: %v", err)
	}
}

func TestVerifyVideoMetricsBitrateCapsAndAllowances(t *testing.T) {
	source := metricsSource()
	if err := VerifyVideoMetrics(source, metricsOutput(source, ptrFloat(8), ptrFloat(6100)), VariantH264, false); err != nil {
		t.Fatalf("h264 6100 should pass: %v", err)
	}
	if err := VerifyVideoMetrics(source, metricsOutput(source, ptrFloat(8), ptrFloat(6200)), VariantH264, false); err == nil || !strings.Contains(err.Error(), "bitrate") {
		t.Fatalf("h264 6200 should fail: %v", err)
	}
	hevcAudio := metricsOutput(source, ptrFloat(8), ptrFloat(4250))
	hevcAudio.ACodec = "aac"
	hevcAudio.AudioBitrateKbps = ptrFloat(200)
	if err := VerifyVideoMetrics(source, hevcAudio, VariantHEVC, false); err != nil {
		t.Fatalf("hevc with measured audio should pass: %v", err)
	}
	hevcNoAudio := metricsOutput(source, ptrFloat(8), ptrFloat(4250))
	if err := VerifyVideoMetrics(source, hevcNoAudio, VariantHEVC, false); err == nil || !strings.Contains(err.Error(), "bitrate") {
		t.Fatalf("hevc without audio must fail: %v", err)
	}
	vp9Audio := metricsOutput(source, ptrFloat(8), ptrFloat(4050))
	vp9Audio.ACodec = "opus"
	if err := VerifyVideoMetrics(source, vp9Audio, VariantVP9, false); err != nil {
		t.Fatalf("vp9 with opus allowance should pass: %v", err)
	}
	vp9TooHigh := metricsOutput(source, ptrFloat(8), ptrFloat(4100))
	vp9TooHigh.ACodec = "opus"
	if err := VerifyVideoMetrics(source, vp9TooHigh, VariantVP9, false); err == nil || !strings.Contains(err.Error(), "bitrate") {
		t.Fatalf("vp9 4100 should fail: %v", err)
	}

	short := metricsSource()
	short.DurationSec = ptrFloat(2)
	if err := VerifyVideoMetrics(short, metricsOutput(short, ptrFloat(2), ptrFloat(5600)), VariantHEVC, false); err != nil {
		t.Fatalf("short clip burst allowance should pass: %v", err)
	}
	shortAudio := metricsOutput(short, ptrFloat(2), ptrFloat(5600))
	shortAudio.ACodec = "aac"
	if err := VerifyVideoMetrics(short, shortAudio, VariantHEVC, false); err != nil {
		t.Fatalf("short clip with audio should still pass: %v", err)
	}
	shortHigh := metricsOutput(short, ptrFloat(2), ptrFloat(5900))
	shortHigh.ACodec = "aac"
	if err := VerifyVideoMetrics(short, shortHigh, VariantHEVC, false); err == nil || !strings.Contains(err.Error(), "bitrate") {
		t.Fatalf("short clip high bitrate should fail: %v", err)
	}
	three := metricsSource()
	three.DurationSec = ptrFloat(3)
	threeAudio := metricsOutput(three, ptrFloat(3), ptrFloat(5600))
	threeAudio.ACodec = "aac"
	if err := VerifyVideoMetrics(three, threeAudio, VariantHEVC, false); err == nil || !strings.Contains(err.Error(), "bitrate") {
		t.Fatalf("three second clip does not get burst allowance: %v", err)
	}

	hevc := metricsSource()
	hevc.VCodec = "hevc"
	hevc.BitrateKbps = ptrFloat(5700)
	hevc.MoovAtEnd = ptrBool(true)
	if err := VerifyVideoMetrics(hevc, hevc, VariantHEVC, true); err != nil {
		t.Fatalf("remux cap should pass: %v", err)
	}
	if err := VerifyVideoMetrics(hevc, hevc, VariantHEVC, false); err == nil || !strings.Contains(err.Error(), "bitrate") {
		t.Fatalf("non-remux cap should fail: %v", err)
	}
	withAudio := *hevc
	withAudio.ACodec = "aac"
	withAudio.AudioBitrateKbps = ptrFloat(120)
	withAudioOut := withAudio
	withAudioOut.BitrateKbps = ptrFloat(6700)
	if err := VerifyVideoMetrics(&withAudio, &withAudioOut, VariantHEVC, true); err != nil {
		t.Fatalf("remux with audio should pass: %v", err)
	}
	withAudioOut.BitrateKbps = ptrFloat(6800)
	if err := VerifyVideoMetrics(&withAudio, &withAudioOut, VariantHEVC, true); err == nil || !strings.Contains(err.Error(), "bitrate") {
		t.Fatalf("remux with audio high bitrate should fail: %v", err)
	}
	shortHevc := withAudio
	shortHevc.DurationSec = ptrFloat(2)
	shortHevcOut := shortHevc
	shortHevcOut.BitrateKbps = ptrFloat(8900)
	if err := VerifyVideoMetrics(&shortHevc, &shortHevcOut, VariantHEVC, true); err != nil {
		t.Fatalf("short remux should pass: %v", err)
	}
}
