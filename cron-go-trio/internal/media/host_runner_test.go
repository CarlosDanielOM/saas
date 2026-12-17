package media

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/core"
)

func TestHostPressureAndTracker(t *testing.T) {
	proc := t.TempDir()
	if err := os.WriteFile(filepath.Join(proc, "loadavg"), []byte("3.25 2.10 1.50 1/200 12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, "meminfo"), []byte("MemTotal:       32000000 kB\nMemAvailable:   12582912 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tk := New(nil, WithProcRoot(proc))
	p, err := tk.ReadHostPressure()
	if err != nil {
		t.Fatal(err)
	}
	if p.Load != 3.25 || p.AvailableMiB != 12288 {
		t.Fatalf("unexpected pressure: %+v", p)
	}
	if !CanStartEncode(p) || ShouldStopEncode(p) {
		t.Fatalf("expected healthy host pressure: %+v", p)
	}

	// Boundary checks
	if !CanStartEncode(HostPressure{Load: 8, AvailableMiB: 8192}) {
		t.Fatalf("exact start threshold should allow encode")
	}
	if CanStartEncode(HostPressure{Load: 8.01, AvailableMiB: 8192}) || CanStartEncode(HostPressure{Load: 8, AvailableMiB: 8191}) {
		t.Fatalf("above start threshold should block encode")
	}
	if ShouldStopEncode(HostPressure{Load: 16, AvailableMiB: 4096}) {
		t.Fatalf("exact stop boundary should not stop")
	}
	if !ShouldStopEncode(HostPressure{Load: 16.01, AvailableMiB: 8192}) || !ShouldStopEncode(HostPressure{Load: 1, AvailableMiB: 4095}) {
		t.Fatalf("severe pressure should trigger stop")
	}

	// Malformed /proc content
	if _, err := ParseHostPressure("not-a-number", "MemAvailable: 1000 kB"); err == nil {
		t.Fatalf("expected error for malformed loadavg")
	}
	if _, err := ParseHostPressure("1.0 1.0 1.0", "MemTotal: 1000 kB"); err == nil {
		t.Fatalf("expected error for missing MemAvailable")
	}

	// Sustained pressure tracker resets on healthy sample
	tracker := NewPressureTracker(15 * time.Second)
	t0 := time.Unix(1700000000, 0).UTC()
	severe := HostPressure{Load: 18, AvailableMiB: 2048}
	healthy := HostPressure{Load: 6, AvailableMiB: 10000}

	if tracker.Record(t0, severe) {
		t.Fatalf("first severe sample must not trip immediately")
	}
	if tracker.Record(t0.Add(10*time.Second), severe) {
		t.Fatalf("10s severe must not trip 15s threshold")
	}
	if tracker.Record(t0.Add(12*time.Second), healthy) {
		t.Fatalf("healthy sample must reset window")
	}
	if tracker.Record(t0.Add(20*time.Second), severe) {
		t.Fatalf("restarted window must not trip at 0s")
	}
	if !tracker.Record(t0.Add(35*time.Second), severe) {
		t.Fatalf("15s sustained severe pressure must trip")
	}
}

func TestStopOrphanProcessesFakeProc(t *testing.T) {
	proc := t.TempDir()
	addProc := func(pid, cmdline string, euid int, environ string) {
		pdir := filepath.Join(proc, pid)
		if err := os.MkdirAll(pdir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pdir, "cmdline"), []byte(cmdline), 0o600); err != nil {
			t.Fatal(err)
		}
		uidStr := strconv.Itoa(euid)
		status := "Name:\ttest\nUid:\t" + uidStr + "\t" + uidStr + "\t" + uidStr + "\t" + uidStr + "\n"
		if err := os.WriteFile(filepath.Join(pdir, "status"), []byte(status), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pdir, "environ"), []byte(environ), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	addProc("101", "/usr/bin/ffmpeg\x00-i\x00in.mp4\x00", 1000, "PATH=/usr/bin\x00"+ChildMarker+"\x00")
	addProc("102", "/usr/bin/ffprobe\x00-i\x00in.mp4\x00", 1000, ChildMarker+"\x00")
	addProc("103", "/usr/bin/nice\x00-n\x0010\x00ffmpeg\x00", 1000, ChildMarker+"\x00")
	addProc("104", "/usr/bin/ffmpeg\x00-metadata\x00"+EncodeMarker+"\x00", 1000, "PATH=/usr/bin\x00")
	addProc("105", "/usr/bin/ffprobe\x00-i\x00api.mp4\x00", 1000, "PATH=/usr/bin\x00") // unmarked API probe -> spare
	addProc("106", "/usr/bin/ffmpeg\x00-i\x00other.mp4\x00", 2000, ChildMarker+"\x00") // other UID -> spare
	addProc("107", "/usr/bin/node\x00cron.js\x00", 1000, ChildMarker+"\x00")           // non-media cmd -> spare
	addProc("108", "/usr/bin/ffmpeg\x00-i\x00self.mp4\x00", 1000, ChildMarker+"\x00")  // self PID -> spare
	addProc("109", "/usr/bin/ffmpeg\x00-i\x00gone.mp4\x00", 1000, ChildMarker+"\x00")  // ESRCH on kill -> ignored

	var killed []int
	count, err := StopOrphanProcesses(OrphanScanOptions{
		ProcRoot: proc,
		EUID:     1000,
		SelfPID:  108,
		Kill: func(pid int) error {
			if pid == 109 {
				return syscall.ESRCH
			}
			killed = append(killed, pid)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(killed)
	want := []int{101, 102, 103, 104}
	if count != len(want) || !slices.Equal(killed, want) {
		t.Fatalf("killed = %v (count=%d), want %v", killed, count, want)
	}
}

func TestWorkDirectoriesAndCleanup(t *testing.T) {
	root := filepath.Join(t.TempDir(), "dima-media-optimize")
	job1, err := CreateJobDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if !jobDirRe.MatchString(filepath.Base(job1)) {
		t.Fatalf("created job dir %q does not match cleanup pattern", filepath.Base(job1))
	}
	keepDir := filepath.Join(root, "keep-café-日本語")
	if err := os.MkdirAll(keepDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(job1, "original"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := PrepareWorkDirectory(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(job1); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected job1 removed, stat err = %v", err)
	}
	if _, err := os.Stat(keepDir); err != nil {
		t.Fatalf("expected unrelated directory preserved, err = %v", err)
	}

	// Unsafe cleanup paths refused
	for _, unsafe := range []string{"", "/", ".", "   "} {
		if err := CleanupWorkDir(unsafe); err == nil {
			t.Fatalf("CleanupWorkDir(%q) should fail", unsafe)
		}
	}
	if err := CleanupWorkDir(keepDir); err != nil {
		t.Fatal(err)
	}

	// VODWorkDir rejects traversal
	for _, badID := range []string{"", "../escape", "a/b", "..", "."} {
		if _, err := VODWorkDir(badID); err == nil {
			t.Fatalf("VODWorkDir(%q) should fail", badID)
		}
	}
	vodDir, err := VODWorkDir("rec-123")
	if err != nil || !strings.HasSuffix(vodDir, "clip-recommendations-rec-123") {
		t.Fatalf("unexpected VODWorkDir: %q err=%v", vodDir, err)
	}
}

func TestMultibyteUTF8TailBufferAndEnvAndTracker(t *testing.T) {
	// 4-byte emoji + 3-byte CJK + 2-byte accented Spanish runes
	sample := "hola café 日本語 🎬🔥✨ end"
	for limit := 1; limit <= len(sample)+2; limit++ {
		trimmed := trimUTF8Tail([]byte(sample), limit)
		if len(trimmed) > limit {
			t.Fatalf("limit=%d produced len=%d", limit, len(trimmed))
		}
		if !utf8.Valid(trimmed) {
			t.Fatalf("limit=%d produced invalid UTF-8: %x", limit, trimmed)
		}
	}

	tb := newTailBuffer(10)
	for _, chunk := range []string{"🎬🎬", "日本語", "café", "🔥ok"} {
		if _, err := tb.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	got := tb.Bytes()
	if len(got) > 10 || !utf8.Valid(got) || !strings.HasSuffix(string(got), "🔥ok") {
		t.Fatalf("unexpected tailBuffer result: %q (%x)", string(got), got)
	}

	// Env var replacement without mutating base slice
	base := []string{"A=1", ChildMarkerKey + "=0", "B=2", ChildMarkerKey + "=old"}
	updated := MediaChildEnv(base)
	if base[1] != ChildMarkerKey+"=0" {
		t.Fatalf("base slice was mutated")
	}
	count := 0
	for _, kv := range updated {
		if strings.HasPrefix(kv, ChildMarkerKey+"=") {
			count++
			if kv != ChildMarker {
				t.Fatalf("unexpected marker entry: %q", kv)
			}
		}
	}
	if count != 1 {
		t.Fatalf("expected exactly 1 marker entry, got %d in %v", count, updated)
	}

	// ProcessTracker tracks, snapshots, kills PGID, falls back to PID
	pt := NewProcessTracker()
	var pgKills, pidKills []int
	pt.killPG = func(pgid int) error {
		pgKills = append(pgKills, pgid)
		if pgid == 42 {
			return syscall.EPERM
		}
		return nil
	}
	pt.killPID = func(pid int) error {
		pidKills = append(pidKills, pid)
		return nil
	}
	pt.track(TrackedProcess{PID: 41, PGID: 41, Command: "ffmpeg"})
	pt.track(TrackedProcess{PID: 42, PGID: 42, Command: "yt-dlp"})
	if len(pt.Active()) != 2 {
		t.Fatalf("expected 2 tracked processes")
	}
	if err := pt.KillAll(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(pgKills)
	if !slices.Equal(pgKills, []int{41, 42}) || !slices.Equal(pidKills, []int{42}) {
		t.Fatalf("pgKills=%v pidKills=%v", pgKills, pidKills)
	}
	pt.untrack(41)
	pt.untrack(42)
	if len(pt.Active()) != 0 {
		t.Fatalf("expected 0 active processes after untrack")
	}

	// ExecRunner dry-run and pre-canceled context guards never spawn OS binaries
	dryEnv := &core.Env{Args: []string{"--dry-run"}}
	dryRunner := NewExecRunner(dryEnv, nil, nil)
	if _, err := dryRunner.Run(context.Background(), CommandSpec{Name: "ffmpeg"}); !errors.Is(err, core.ErrDryRun) {
		t.Fatalf("expected core.ErrDryRun in dry-run mode, got %v", err)
	}

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	normalRunner := NewExecRunner(nil, nil, nil)
	if _, err := normalRunner.Run(cctx, CommandSpec{Name: "ffmpeg"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for canceled ctx, got %v", err)
	}
}
