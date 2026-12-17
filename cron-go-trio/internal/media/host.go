package media

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	mibBytes      = 1024.0 * 1024.0
	jobDirChars   = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	jobDirRetries = 64
)

var (
	memAvailableRe = regexp.MustCompile(`(?m)^MemAvailable:\s+(\d+)\s+kB$`)
	procUIDRe      = regexp.MustCompile(`(?m)^Uid:\s+\d+\s+(\d+)`)
	numericPIDRe   = regexp.MustCompile(`^\d+$`)
	jobDirRe       = regexp.MustCompile(`^job-[A-Za-z0-9]{6}$`)
)

// HostPressure holds the 1-minute load average and available memory in MiB.
type HostPressure struct {
	Load         float64
	AvailableMiB float64
}

// ParseHostPressure parses Linux /proc/loadavg and /proc/meminfo contents.
func ParseHostPressure(loadavg, meminfo string) (HostPressure, error) {
	fields := strings.Fields(loadavg)
	if len(fields) == 0 {
		return HostPressure{}, errors.New("Could not read host pressure")
	}
	load, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsNaN(load) || math.IsInf(load, 0) {
		return HostPressure{}, errors.New("Could not read host pressure")
	}
	matches := memAvailableRe.FindStringSubmatch(meminfo)
	if len(matches) != 2 {
		return HostPressure{}, errors.New("Could not read host pressure")
	}
	kb, err := strconv.ParseFloat(matches[1], 64)
	if err != nil || math.IsNaN(kb) || math.IsInf(kb, 0) {
		return HostPressure{}, errors.New("Could not read host pressure")
	}
	availableMiB := kb * 1024.0 / mibBytes
	if math.IsNaN(availableMiB) || math.IsInf(availableMiB, 0) {
		return HostPressure{}, errors.New("Could not read host pressure")
	}
	return HostPressure{Load: load, AvailableMiB: availableMiB}, nil
}

// ReadHostPressureFrom reads loadavg and meminfo under procRoot (usually "/proc").
func ReadHostPressureFrom(procRoot string) (HostPressure, error) {
	if procRoot == "" {
		procRoot = "/proc"
	}
	loadBytes, err := os.ReadFile(filepath.Join(procRoot, "loadavg"))
	if err != nil {
		return HostPressure{}, err
	}
	memBytes, err := os.ReadFile(filepath.Join(procRoot, "meminfo"))
	if err != nil {
		return HostPressure{}, err
	}
	return ParseHostPressure(string(loadBytes), string(memBytes))
}

// ReadHostPressure reads host load and available memory from the toolkit's procRoot.
func (t *Toolkit) ReadHostPressure() (HostPressure, error) {
	return ReadHostPressureFrom(t.procRoot)
}

// CanStartEncode reports whether host resources allow starting a new encode.
func CanStartEncode(p HostPressure) bool {
	return p.Load <= 8 && p.AvailableMiB >= 8*1024
}

// ShouldStopEncode reports whether host pressure is severe enough to abort work.
func ShouldStopEncode(p HostPressure) bool {
	return p.Load > 16 || p.AvailableMiB < 4*1024
}

// PressureTracker tracks sustained severe host pressure across periodic samples.
type PressureTracker struct {
	sustained      time.Duration
	pressuredSince time.Time
	pressured      bool
}

// NewPressureTracker creates a sustained-pressure tracker (defaults to 15s).
func NewPressureTracker(sustained time.Duration) *PressureTracker {
	if sustained <= 0 {
		sustained = SustainedPressureDuration
	}
	return &PressureTracker{sustained: sustained}
}

// Record updates pressure state at now and returns true once severe pressure
// has persisted for at least the sustained threshold.
func (pt *PressureTracker) Record(now time.Time, p HostPressure) bool {
	if !ShouldStopEncode(p) {
		pt.Reset()
		return false
	}
	if !pt.pressured {
		pt.pressured = true
		pt.pressuredSince = now
	}
	return now.Sub(pt.pressuredSince) >= pt.sustained
}

// Reset clears any active pressure window.
func (pt *PressureTracker) Reset() {
	pt.pressured = false
	pt.pressuredSince = time.Time{}
}

// OrphanScanOptions configures scanning /proc for left-behind worker media processes.
type OrphanScanOptions struct {
	ProcRoot     string
	EUID         int
	SelfPID      int
	Commands     []string
	EnvMarker    string
	LegacyMarker string
	Kill         func(pid int) error
}

func isIgnorableProcErr(err error) bool {
	return errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.ENOENT) ||
		errors.Is(err, syscall.ESRCH) ||
		errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.EPERM)
}

// StopOrphanProcesses scans procRoot for processes owned by EUID whose command
// is in Commands and whose environment contains EnvMarker (or for ffmpeg, whose
// argv contains -metadata LegacyMarker), and kills them with opts.Kill.
// Returns the number of processes killed.
func StopOrphanProcesses(opts OrphanScanOptions) (int, error) {
	procRoot := opts.ProcRoot
	if procRoot == "" {
		procRoot = "/proc"
	}
	commands := opts.Commands
	if len(commands) == 0 {
		commands = []string{"ffmpeg", "ffprobe", "nice"}
	}
	envMarker := opts.EnvMarker
	if envMarker == "" {
		envMarker = ChildMarker
	}
	legacyMarker := opts.LegacyMarker
	if legacyMarker == "" {
		legacyMarker = EncodeMarker
	}
	killFn := opts.Kill
	if killFn == nil {
		killFn = func(pid int) error {
			return syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	selfPID := opts.SelfPID
	if selfPID == 0 {
		selfPID = os.Getpid()
	}

	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return 0, err
	}

	killed := 0
	for _, entry := range entries {
		name := entry.Name()
		if !numericPIDRe.MatchString(name) {
			continue
		}
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 0 || pid == selfPID {
			continue
		}

		dir := filepath.Join(procRoot, name)
		cmdlineBytes, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil {
			if isIgnorableProcErr(err) {
				continue
			}
			return killed, err
		}
		args := strings.Split(string(cmdlineBytes), "\x00")
		if len(args) == 0 || args[0] == "" {
			continue
		}
		cmdBase := filepath.Base(args[0])
		if !slices.Contains(commands, cmdBase) {
			continue
		}

		statusBytes, err := os.ReadFile(filepath.Join(dir, "status"))
		if err != nil {
			if isIgnorableProcErr(err) {
				continue
			}
			return killed, err
		}
		uidMatch := procUIDRe.FindStringSubmatch(string(statusBytes))
		if len(uidMatch) != 2 {
			continue
		}
		effectiveUID, err := strconv.Atoi(uidMatch[1])
		if err != nil || effectiveUID != opts.EUID {
			continue
		}

		matched := false
		if cmdBase == "ffmpeg" && legacyMarker != "" {
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "-metadata" && args[i+1] == legacyMarker {
					matched = true
					break
				}
			}
		}
		if !matched {
			environBytes, err := os.ReadFile(filepath.Join(dir, "environ"))
			if err != nil {
				if isIgnorableProcErr(err) {
					continue
				}
				return killed, err
			}
			for _, envEntry := range bytes.Split(environBytes, []byte{0}) {
				if string(envEntry) == envMarker {
					matched = true
					break
				}
			}
		}
		if !matched {
			continue
		}

		if err := killFn(pid); err != nil {
			if isIgnorableProcErr(err) {
				continue
			}
			return killed, err
		}
		killed++
	}
	return killed, nil
}

// StopOrphanProcesses runs an orphan scan using the toolkit's procRoot, EUID, and kill hook as defaults.
func (t *Toolkit) StopOrphanProcesses(opts OrphanScanOptions) (int, error) {
	if opts.ProcRoot == "" {
		opts.ProcRoot = t.procRoot
	}
	if opts.Kill == nil {
		opts.Kill = t.killPID
	}
	return StopOrphanProcesses(opts)
}

// StopOrphanMediaProcesses kills left-behind worker-marked ffmpeg, ffprobe, and
// nice processes (and legacy media-optimize ffmpeg children) owned by the
// current effective UID.
func (t *Toolkit) StopOrphanMediaProcesses() error {
	_, err := StopOrphanProcesses(OrphanScanOptions{
		ProcRoot:     t.procRoot,
		EUID:         t.euid(),
		SelfPID:      os.Getpid(),
		Commands:     []string{"ffmpeg", "ffprobe", "nice"},
		EnvMarker:    ChildMarker,
		LegacyMarker: EncodeMarker,
		Kill:         t.killPID,
	})
	return err
}

// DefaultMediaOptimizeWorkDir returns the default scratch root for media-optimize.
func DefaultMediaOptimizeWorkDir() string {
	return filepath.Join(os.TempDir(), "dima-media-optimize")
}

// VODWorkDir returns the per-job scratch directory path for vod-clip-recommender.
func VODWorkDir(id string) (string, error) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" || strings.ContainsAny(trimmed, "/\\") || trimmed == "." || trimmed == ".." {
		return "", errors.New("invalid VOD work directory id")
	}
	return filepath.Join(os.TempDir(), "clip-recommendations-"+trimmed), nil
}

// PrepareWorkDirectory creates directory with 0700 permissions and removes any
// leftover job-XXXXXX scratch directories inside it.
func PrepareWorkDirectory(directory string) error {
	if strings.TrimSpace(directory) == "" {
		return errors.New("work directory path is required")
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() && jobDirRe.MatchString(entry.Name()) {
			if err := os.RemoveAll(filepath.Join(directory, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// CreateJobDir creates a 0700 scratch directory named job-<6 alnum> under parent,
// matching the pattern cleaned by PrepareWorkDirectory.
func CreateJobDir(parent string) (string, error) {
	if strings.TrimSpace(parent) == "" {
		return "", errors.New("parent directory is required")
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	var rnd [6]byte
	var suffix [6]byte
	for attempt := 0; attempt < jobDirRetries; attempt++ {
		if _, err := rand.Read(rnd[:]); err != nil {
			return "", err
		}
		for i, b := range rnd {
			suffix[i] = jobDirChars[int(b)%len(jobDirChars)]
		}
		dir := filepath.Join(parent, "job-"+string(suffix[:]))
		err := os.Mkdir(dir, 0o700)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("could not allocate unique job directory under %s", parent)
}

// CleanupWorkDir safely removes a temporary job directory and its contents.
func CleanupWorkDir(directory string) error {
	cleaned := filepath.Clean(strings.TrimSpace(directory))
	if cleaned == "" || cleaned == "." || cleaned == "/" {
		return errors.New("refusing to remove unsafe directory path")
	}
	err := os.RemoveAll(cleaned)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// CleanupFile removes a single temporary file, ignoring os.ErrNotExist.
func CleanupFile(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
