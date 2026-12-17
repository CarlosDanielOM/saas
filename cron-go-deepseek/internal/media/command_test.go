package media

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTailBufferKeepsBoundedTail(t *testing.T) {
	buffer := newTailBuffer(5)
	for _, chunk := range []string{"abc", "def", "ghij"} {
		if n, err := buffer.Write([]byte(chunk)); err != nil || n != len(chunk) {
			t.Fatalf("Write(%q) = %d,%v", chunk, n, err)
		}
	}
	if got := string(buffer.Bytes()); got != "fghij" {
		t.Fatalf("tail = %q; want fghij", got)
	}
	large := newTailBuffer(3)
	_, _ = large.Write([]byte("123456789"))
	if got := string(large.Bytes()); got != "789" {
		t.Fatalf("large tail = %q; want 789", got)
	}
	zero := newTailBuffer(0)
	_, _ = zero.Write([]byte("ignored"))
	if len(zero.Bytes()) != 0 {
		t.Fatal("zero-size tail buffer must discard output")
	}
	if got := string(newTailBuffer(2).Bytes()); got != "" {
		t.Fatalf("empty buffer = %q", got)
	}
}

func TestTailUTF8KeepsRuneBoundary(t *testing.T) {
	text := strings.Repeat("é", 10)
	got := TailUTF8([]byte(text), 5)
	if !utf8.ValidString(got) {
		t.Fatalf("TailUTF8 produced invalid UTF-8: %q", got)
	}
	if got != "éé" {
		t.Fatalf("TailUTF8(5) = %q; want éé", got)
	}
	invalid := []byte{0xff, 'a', 'b'}
	if got := TailUTF8(invalid, 2); got != "ab" {
		t.Fatalf("TailUTF8 invalid suffix = %q", got)
	}
	if got := TailUTF8([]byte("abc"), 0); got != "" {
		t.Fatalf("TailUTF8(0) = %q", got)
	}
}

func TestCommandErrorFormattingIsBoundedAndUTF8(t *testing.T) {
	stderr := []byte("prefix " + strings.Repeat("é", 400) + " suffix\n")
	err := &CommandError{Name: "ffprobe", ExitCode: 1, Stderr: stderr}
	message := err.Error()
	if !utf8.ValidString(message) {
		t.Fatal("CommandError message must be valid UTF-8")
	}
	if !strings.Contains(message, "ffprobe exited (1)") {
		t.Fatalf("unexpected error message: %q", message)
	}
	if len(message) > 700 {
		t.Fatalf("error message is not bounded: %d bytes", len(message))
	}
	if !strings.Contains(err.Error(), "suffix") {
		t.Fatalf("error message must retain stderr tail: %q", message)
	}
	signalErr := &CommandError{Name: "ffmpeg", ExitCode: -1, Signal: "SIGKILL"}
	if got := signalErr.Error(); got != "ffmpeg exited (SIGKILL)" {
		t.Fatalf("signal error = %q", got)
	}
}

func TestCommandRespectsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Command(ctx, "ffmpeg", "-version"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Command error = %v; want context.Canceled", err)
	}
	cause := errors.New("worker shutdown")
	causeCtx, cancelCause := context.WithCancelCause(context.Background())
	cancelCause(cause)
	if _, err := Command(causeCtx, "ffmpeg", "-version"); !errors.Is(err, cause) {
		t.Fatalf("caused Command error = %v; want custom cause", err)
	}
}

func TestEnvironmentWithReplacesMarkerOnce(t *testing.T) {
	base := []string{"PATH=/usr/bin", MediaChildEnvKey + "=old", "LANG=C"}
	got := environmentWith(base, MediaChildEnvKey, MediaChildEnvValue)
	want := []string{"PATH=/usr/bin", "LANG=C", MediaChildMarker}
	if len(got) != len(want) {
		t.Fatalf("environment = %v; want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("environment = %v; want %v", got, want)
		}
	}
}
