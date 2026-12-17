package mediaoptimize

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/media"
)

func TestVariantKeyShapesAndUTF8Prefix(t *testing.T) {
	key, err := VariantKey("original.mp4", media.VariantVP9)
	if err != nil {
		t.Fatalf("VariantKey: %v", err)
	}
	if !regexp.MustCompile(`^opt/[0-9a-f]{16}-vp9\.webm$`).MatchString(key) {
		t.Fatalf("root key = %q", key)
	}
	key, err = VariantKey("directory/sub/original.png", media.VariantWebP)
	if err != nil {
		t.Fatalf("VariantKey: %v", err)
	}
	if !regexp.MustCompile(`^directory/sub/opt/[0-9a-f]{16}-webp\.webp$`).MatchString(key) {
		t.Fatalf("nested key = %q", key)
	}
	key, err = VariantKey("私の動画🎬/original.mp4", media.VariantH264)
	if err != nil {
		t.Fatalf("VariantKey: %v", err)
	}
	if !strings.HasPrefix(key, "私の動画🎬/opt/") || !strings.HasSuffix(key, "-h264.mp4") || !utf8.ValidString(key) {
		t.Fatalf("utf8 key = %q", key)
	}
	first, err := variantKeyWith("files/original.mp4", media.VariantH264, bytes.NewReader([]byte{0, 1, 2, 3, 4, 5, 6, 7}))
	if err != nil {
		t.Fatalf("variantKeyWith: %v", err)
	}
	if first != "files/opt/0001020304050607-h264.mp4" {
		t.Fatalf("deterministic key = %q", first)
	}
	if _, err := VariantKey("file", media.VariantKind("av1")); err == nil {
		t.Fatal("unsupported kind must fail")
	}
}

func TestErrorTextBoundsMultibyteByRunesAndKeepsValidUTF8(t *testing.T) {
	if got := errorText(nil); got != "" {
		t.Fatalf("nil error text = %q", got)
	}
	short := errors.New("café 🎬")
	if got := errorText(short); got != "café 🎬" {
		t.Fatalf("short text = %q", got)
	}
	longRunes := strings.Repeat("é", maxErrorRunes+50)
	got := errorText(errors.New(longRunes))
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) != maxErrorRunes || strings.Trim(got, "é") != "" {
		t.Fatalf("bounded runes = %d valid=%v", utf8.RuneCountInString(got), utf8.ValidString(got))
	}
	emoji := strings.Repeat("🎬", maxErrorRunes+7)
	got = errorText(errors.New(emoji))
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) != maxErrorRunes || strings.Trim(got, "🎬") != "" {
		t.Fatalf("bounded emoji runes = %d valid=%v", utf8.RuneCountInString(got), utf8.ValidString(got))
	}
	invalid := errorText(errors.New(string([]byte{0xff, 0xfe}) + "ok"))
	if !utf8.ValidString(invalid) || !strings.HasSuffix(invalid, "ok") {
		t.Fatalf("invalid utf8 sanitized = %q", invalid)
	}
	boundary := strings.Repeat("a", maxErrorRunes) + "🎬"
	got = errorText(errors.New(boundary))
	want := strings.Repeat("a", maxErrorRunes-1) + "🎬"
	if got != want || !utf8.ValidString(got) {
		t.Fatalf("mixed boundary tail wrong: %q", got)
	}
}

func TestStringSetPreservesInsertionOrder(t *testing.T) {
	set := newStringSet([]string{"b", "a", "b", "c"})
	if got := set.Values(); len(got) != 3 || got[0] != "b" || got[1] != "a" || got[2] != "c" {
		t.Fatalf("values = %#v", got)
	}
	set.Add("d")
	set.Delete("a")
	set.Add("a")
	if got := set.Values(); len(got) != 4 || got[0] != "b" || got[1] != "c" || got[2] != "d" || got[3] != "a" {
		t.Fatalf("values after edits = %#v", got)
	}
	if !set.Contains("a") || set.Contains("missing") {
		t.Fatal("contains mismatch")
	}
}

func TestCreateJobDirectoryMatchesCleanupPattern(t *testing.T) {
	parent := t.TempDir()
	reader := &patternReader{}
	directory, err := createJobDirectory(parent, reader)
	if err != nil {
		t.Fatalf("createJobDirectory: %v", err)
	}
	base := filepath.Base(directory)
	if !regexp.MustCompile(`^job-[A-Za-z0-9]{6}$`).MatchString(base) {
		t.Fatalf("directory name = %q", base)
	}
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("directory stat = %v, %v", info, err)
	}
	if err := os.Remove(directory); err != nil {
		t.Fatalf("Remove: %v", err)
	}
}

func TestRetryDelayForAttempt(t *testing.T) {
	if got := retryDelayForAttempt(1); got != 10*time.Minute {
		t.Fatalf("attempt 1 delay = %s", got)
	}
	if got := retryDelayForAttempt(2); got != time.Hour {
		t.Fatalf("attempt 2 delay = %s", got)
	}
	if got := retryDelayForAttempt(0); got != 10*time.Minute {
		t.Fatalf("attempt 0 delay = %s", got)
	}
}
