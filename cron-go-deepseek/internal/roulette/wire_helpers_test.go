package roulette

import (
	"math"
	"testing"
)

func TestRouletteTrimAndNumberHelpers(t *testing.T) {
	if err := validateChannel("\ufeff"); err == nil {
		t.Fatal("BOM-only channel should trim to empty and be rejected")
	}
	if err := validateChannel("\u0085"); err != nil {
		t.Fatalf("NEL channel must not be trimmed by JS trim: %v", err)
	}
	if value, ok := jsToNumber("\ufeff42"); !ok || value != 42 {
		t.Fatalf("jsToNumber BOM = %v ok=%v", value, ok)
	}
	if value, ok := jsToNumber("\u008542"); !ok || !math.IsNaN(value) {
		t.Fatalf("jsToNumber NEL = %v ok=%v, want NaN", value, ok)
	}
}
