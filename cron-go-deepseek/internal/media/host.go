package media

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

const (
	// MediaChildEnvKey/MediaChildEnvValue mark media worker processes so a
	// restarted cron worker can stop its own orphans.
	MediaChildEnvKey   = "DIMA_MEDIA_OPTIMIZE_CHILD"
	MediaChildEnvValue = "1"
	MediaChildMarker   = MediaChildEnvKey + "=" + MediaChildEnvValue
)

// MediaChildEnvironment returns the current environment with the media child
// marker set exactly once.
func MediaChildEnvironment() []string {
	return environmentWith(os.Environ(), MediaChildEnvKey, MediaChildEnvValue)
}

func environmentWith(base []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(base)+1)
	for _, entry := range base {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, prefix+value)
}

// HostPressure is the host load and available memory snapshot used by the
// media worker's admission and abort gates.
type HostPressure struct {
	Load         float64
	AvailableMiB float64
}

var availableMemoryPattern = regexp.MustCompile(`(?m)^MemAvailable:\s+(\d+)\s+kB$`)

// ParseHostPressure parses /proc/loadavg and /proc/meminfo text. It is pure
// for deterministic tests.
func ParseHostPressure(loadavg, meminfo string) (HostPressure, error) {
	fields := strings.Fields(loadavg)
	if len(fields) == 0 {
		return HostPressure{}, errors.New("Could not read host pressure")
	}
	load, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsNaN(load) || math.IsInf(load, 0) {
		return HostPressure{}, errors.New("Could not read host pressure")
	}
	match := availableMemoryPattern.FindStringSubmatch(meminfo)
	if match == nil {
		return HostPressure{}, errors.New("Could not read host pressure")
	}
	kilobytes, err := strconv.ParseFloat(match[1], 64)
	if err != nil || math.IsNaN(kilobytes) || math.IsInf(kilobytes, 0) {
		return HostPressure{}, errors.New("Could not read host pressure")
	}
	availableMiB := kilobytes * 1024 / (1024 * 1024)
	if math.IsNaN(availableMiB) || math.IsInf(availableMiB, 0) {
		return HostPressure{}, errors.New("Could not read host pressure")
	}
	return HostPressure{Load: load, AvailableMiB: availableMiB}, nil
}

// ReadHostPressure reads Linux /proc/loadavg and /proc/meminfo.
func ReadHostPressure(ctx context.Context) (HostPressure, error) {
	if cause := contextCause(ctx); cause != nil {
		return HostPressure{}, cause
	}
	loadavg, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return HostPressure{}, err
	}
	if cause := contextCause(ctx); cause != nil {
		return HostPressure{}, cause
	}
	meminfo, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return HostPressure{}, err
	}
	if cause := contextCause(ctx); cause != nil {
		return HostPressure{}, cause
	}
	return ParseHostPressure(string(loadavg), string(meminfo))
}

// CanStartEncode is the worker load gate (load <= 8 and at least 8 GiB free).
func CanStartEncode(pressure HostPressure) bool {
	return pressure.Load <= 8 && pressure.AvailableMiB >= 8*1024
}

// ShouldStopEncode is the sustained severe-pressure abort condition.
func ShouldStopEncode(pressure HostPressure) bool {
	return pressure.Load > 16 || pressure.AvailableMiB < 4*1024
}

var orphanJobDirectory = regexp.MustCompile(`^job-[A-Za-z0-9]{6}$`)
var effectiveUIDPattern = regexp.MustCompile(`(?m)^Uid:\s+\d+\s+(\d+)`)

// PrepareWorkDirectory creates the worker scratch directory with 0700 (when
// new) and removes leftover job-XXXXXX directories from a previous lease.
func PrepareWorkDirectory(ctx context.Context, directory string) error {
	if cause := contextCause(ctx); cause != nil {
		return cause
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if cause := contextCause(ctx); cause != nil {
			return cause
		}
		if entry.IsDir() && orphanJobDirectory.MatchString(entry.Name()) {
			if err := os.RemoveAll(filepath.Join(directory, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func parseEffectiveUID(status string) (int, bool) {
	match := effectiveUIDPattern.FindStringSubmatch(status)
	if match == nil {
		return 0, false
	}
	uid, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, false
	}
	return uid, true
}

// IsLegacyEncoderArgs recognizes ffmpeg encoders started before the child
// environment marker existed.
func IsLegacyEncoderArgs(args []string) bool {
	for index, arg := range args {
		if arg == "-metadata" && index+1 < len(args) && args[index+1] == EncodeMarker {
			return true
		}
	}
	return false
}

func containsMediaChildMarker(environ string) bool {
	for _, entry := range strings.Split(environ, "\x00") {
		if entry == MediaChildMarker {
			return true
		}
	}
	return false
}

func shouldStopOwnedMediaProcess(command string, args []string, environ string, effectiveUID, currentUID int) bool {
	if command != "ffmpeg" && command != "ffprobe" && command != "nice" {
		return false
	}
	if effectiveUID != currentUID {
		return false
	}
	if command == "ffmpeg" && IsLegacyEncoderArgs(args) {
		return true
	}
	return containsMediaChildMarker(environ)
}

func ignorableProcError(err error) bool {
	if err == nil {
		return false
	}
	return os.IsNotExist(err) ||
		errors.Is(err, syscall.ESRCH) ||
		errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.EPERM)
}

func isNumericProcessID(name string) bool {
	if name == "" {
		return false
	}
	for _, char := range name {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

// StopOrphanMediaProcesses kills same-UID ffmpeg/ffprobe/nice processes that
// carry the media child marker or the legacy encode metadata marker. Run this
// inside cron's PID namespace before starting work.
func StopOrphanMediaProcesses(ctx context.Context) error {
	if cause := contextCause(ctx); cause != nil {
		return cause
	}
	currentUID := os.Geteuid()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if cause := contextCause(ctx); cause != nil {
			return cause
		}
		if !isNumericProcessID(entry.Name()) {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		directory := filepath.Join("/proc", entry.Name())
		cmdlineBytes, err := os.ReadFile(filepath.Join(directory, "cmdline"))
		if err != nil {
			if ignorableProcError(err) {
				continue
			}
			return err
		}
		args := strings.Split(string(cmdlineBytes), "\x00")
		command := ""
		if len(args) > 0 {
			command = filepath.Base(args[0])
		}
		if command != "ffmpeg" && command != "ffprobe" && command != "nice" {
			continue
		}
		statusBytes, err := os.ReadFile(filepath.Join(directory, "status"))
		if err != nil {
			if ignorableProcError(err) {
				continue
			}
			return err
		}
		effectiveUID, ok := parseEffectiveUID(string(statusBytes))
		if !ok || effectiveUID != currentUID {
			continue
		}
		environ := ""
		if !(command == "ffmpeg" && IsLegacyEncoderArgs(args)) {
			environBytes, err := os.ReadFile(filepath.Join(directory, "environ"))
			if err != nil {
				if ignorableProcError(err) {
					continue
				}
				return err
			}
			environ = string(environBytes)
			if !shouldStopOwnedMediaProcess(command, args, environ, effectiveUID, currentUID) {
				continue
			}
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !ignorableProcError(err) {
			return fmt.Errorf("could not stop orphan media process %d: %w", pid, err)
		}
	}
	return nil
}
