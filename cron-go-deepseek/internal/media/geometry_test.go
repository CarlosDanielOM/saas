package media

import (
	"math"
	"testing"
)

func TestDisplayGeometryAppliesSARBeforeRotation(t *testing.T) {
	tests := []struct {
		width, height float64
		sar           string
		rotation      int
		wantW, wantH  float64
	}{
		{720, 576, "16:15", 0, 768, 576},
		{720, 576, "16:15", 90, 576, 768},
		{320, 240, "0:1", 270, 240, 320},
		{320, 240, "1:1", 180, 320, 240},
	}
	for _, test := range tests {
		w, h := DisplaySize(test.width, test.height, test.sar, test.rotation)
		if w != test.wantW || h != test.wantH {
			t.Fatalf("DisplaySize(%v,%v,%q,%d) = %v,%v; want %v,%v",
				test.width, test.height, test.sar, test.rotation, w, h, test.wantW, test.wantH)
		}
	}
}

func TestTargetSizeFitsOrientationAndNeverUpscales(t *testing.T) {
	tests := []struct {
		width, height float64
		image         bool
		wantW, wantH  int
	}{
		{1440, 1440, false, 1080, 1080},
		{1600, 1200, false, 1440, 1080},
		{2160, 3840, false, 1080, 1920},
		{3840, 2160, false, 1920, 1080},
		{853, 479, false, 852, 478},
		{100, 90, false, 100, 90},
		{1080, 1920, true, 607, 1080},
		{853, 479, true, 853, 479},
	}
	for _, test := range tests {
		w, h := TargetSize(test.width, test.height, test.image)
		if w != test.wantW || h != test.wantH {
			t.Fatalf("TargetSize(%v,%v,%v) = %d,%d; want %d,%d",
				test.width, test.height, test.image, w, h, test.wantW, test.wantH)
		}
	}
}

func TestAverageFPSAndTargetFPS(t *testing.T) {
	if fps, ok := AverageFPS("30000/1001", "600/1"); !ok || math.Abs(fps-30000.0/1001.0) > 1e-9 {
		t.Fatalf("AverageFPS 30000/1001 = %v,%v", fps, ok)
	}
	if _, ok := AverageFPS("0/0", "600/1"); ok {
		t.Fatal("AverageFPS 0/0 with 600/1 must be unknown")
	}
	if fps, ok := AverageFPS("0/0", "120/1"); !ok || fps != 120 {
		t.Fatalf("AverageFPS 0/0 with 120/1 = %v,%v; want 120", fps, ok)
	}
	if _, ok := AverageFPS("0/1", "30/1"); ok {
		t.Fatal("AverageFPS 0/1 must be unknown")
	}
	for _, fps := range []float64{49, 50, 51} {
		if target, ok := TargetFPS(ptrFloat(fps)); !ok || target != 25 {
			t.Fatalf("TargetFPS(%v) = %d,%v; want 25", fps, target, ok)
		}
	}
	for _, fps := range []float64{30.51, 48, 52, 60} {
		if target, ok := TargetFPS(ptrFloat(fps)); !ok || target != 30 {
			t.Fatalf("TargetFPS(%v) = %d,%v; want 30", fps, target, ok)
		}
	}
	for _, fps := range []*float64{nil, ptrFloat(25), ptrFloat(30), ptrFloat(30.5)} {
		if target, ok := TargetFPS(fps); ok || target != 0 {
			t.Fatalf("TargetFPS(%v) = %d,%v; want none", fps, target, ok)
		}
	}
}

func TestExceedsBoxUsesOrientationAwareSides(t *testing.T) {
	if ExceedsBox(1920, 1080, 1920, 1080) {
		t.Fatal("exact bounds must fit")
	}
	if !ExceedsBox(1080, 1921, 1920, 1080) {
		t.Fatal("portrait exceeding long side must fail")
	}
	if !ExceedsBox(1440, 1440, 1920, 1080) {
		t.Fatal("square exceeding short side must fail")
	}
}
