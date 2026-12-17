package media

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseHostPressure(t *testing.T) {
	meminfo := "MemTotal:       16384000 kB\nMemFree:         1000000 kB\nMemAvailable:    8192000 kB\n"
	pressure, err := ParseHostPressure("0.42 0.30 0.25 1/100 123\n", meminfo)
	if err != nil {
		t.Fatalf("ParseHostPressure: %v", err)
	}
	if pressure.Load != 0.42 || pressure.AvailableMiB != 8000 {
		t.Fatalf("pressure = %+v; want load 0.42 available 8000", pressure)
	}
	for _, bad := range []struct{ load, mem string }{
		{"", meminfo},
		{"abc 1 1", meminfo},
		{"NaN", meminfo},
		{"0.1", "MemTotal: 100 kB\n"},
		{"0.1", "MemAvailable: 100 MB\n"},
	} {
		if _, err := ParseHostPressure(bad.load, bad.mem); err == nil {
			t.Fatalf("ParseHostPressure(%q, %q) should fail", bad.load, bad.mem)
		}
	}
}

func TestCanStartAndShouldStopEncode(t *testing.T) {
	if !CanStartEncode(HostPressure{Load: 8, AvailableMiB: 8 * 1024}) {
		t.Fatal("load 8 and 8 GiB should allow encode")
	}
	if CanStartEncode(HostPressure{Load: 8.01, AvailableMiB: 9000}) {
		t.Fatal("load above 8 must not allow encode")
	}
	if CanStartEncode(HostPressure{Load: 1, AvailableMiB: 8191}) {
		t.Fatal("under 8 GiB must not allow encode")
	}
	if ShouldStopEncode(HostPressure{Load: 16, AvailableMiB: 4096}) {
		t.Fatal("exact thresholds must not stop encode")
	}
	if !ShouldStopEncode(HostPressure{Load: 16.01, AvailableMiB: 9000}) {
		t.Fatal("load above 16 must stop")
	}
	if !ShouldStopEncode(HostPressure{Load: 1, AvailableMiB: 4095}) {
		t.Fatal("under 4 GiB must stop")
	}
}

func TestPrepareWorkDirectoryRemovesOnlyJobScratch(t *testing.T) {
	directory := t.TempDir()
	matching := filepath.Join(directory, "job-AbC123")
	other := filepath.Join(directory, "keep-me")
	if err := os.MkdirAll(filepath.Join(matching, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(matching, "nested", "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(directory, "job-short"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "job-file1"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PrepareWorkDirectory(context.Background(), directory); err != nil {
		t.Fatalf("PrepareWorkDirectory: %v", err)
	}
	if _, err := os.Stat(matching); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("job directory still exists: %v", err)
	}
	for _, untouched := range []string{other, filepath.Join(directory, "job-short"), filepath.Join(directory, "job-file1")} {
		if _, err := os.Stat(untouched); err != nil {
			t.Fatalf("%s should remain: %v", untouched, err)
		}
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := PrepareWorkDirectory(canceled, directory); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled PrepareWorkDirectory error = %v", err)
	}
}

func TestMediaChildEnvironmentMarker(t *testing.T) {
	entries := MediaChildEnvironment()
	count := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry, MediaChildEnvKey+"=") {
			count++
			if entry != MediaChildMarker {
				t.Fatalf("marker entry = %q", entry)
			}
		}
	}
	if count != 1 {
		t.Fatalf("marker count = %d; want 1", count)
	}
}

func TestShouldStopOwnedMediaProcess(t *testing.T) {
	legacyArgs := []string{"ffmpeg", "-i", "in.mp4", "-metadata", EncodeMarker, "out.mp4"}
	if !shouldStopOwnedMediaProcess("ffmpeg", legacyArgs, "", 1000, 1000) {
		t.Fatal("legacy ffmpeg encoder should match")
	}
	if shouldStopOwnedMediaProcess("ffmpeg", legacyArgs, "", 1001, 1000) {
		t.Fatal("different UID must not match")
	}
	if shouldStopOwnedMediaProcess("ffmpeg", []string{"ffmpeg", "-i", "in"}, "", 1000, 1000) {
		t.Fatal("unmarked ffmpeg must not match")
	}
	markedEnv := "PATH=/usr/bin\x00" + MediaChildMarker + "\x00"
	if !shouldStopOwnedMediaProcess("ffprobe", []string{"ffprobe"}, markedEnv, 1000, 1000) {
		t.Fatal("marked ffprobe should match")
	}
	if !shouldStopOwnedMediaProcess("nice", []string{"nice", "-n", "10", "ffmpeg"}, markedEnv, 1000, 1000) {
		t.Fatal("marked nice wrapper should match")
	}
	if shouldStopOwnedMediaProcess("bash", []string{"bash"}, markedEnv, 1000, 1000) {
		t.Fatal("unrelated command must not match")
	}
	if !IsLegacyEncoderArgs(legacyArgs) {
		t.Fatal("legacy encoder args not detected")
	}
	if IsLegacyEncoderArgs([]string{"ffmpeg", "-metadata"}) {
		t.Fatal("trailing -metadata is not an encoder marker")
	}
	uid, ok := parseEffectiveUID("Name:\tffmpeg\nUid:\t1000\t1001\t1000\t1000\n")
	if !ok || uid != 1001 {
		t.Fatalf("effective UID = %d,%v; want 1001", uid, ok)
	}
	if _, ok := parseEffectiveUID("Name:\tffmpeg\n"); ok {
		t.Fatal("status without Uid must not parse")
	}
	if !isNumericProcessID("12345") || isNumericProcessID("12a") || isNumericProcessID("") {
		t.Fatal("numeric PID validation failed")
	}
}

func TestStopOrphanMediaProcessesRespectsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := StopOrphanMediaProcesses(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled StopOrphanMediaProcesses error = %v", err)
	}
}
