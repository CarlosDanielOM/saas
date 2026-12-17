package metrics

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/platform"
)

type runtimeStatsSource interface {
	sample() (rssBytes uint64, heapBytes uint64, cpuSeconds float64)
}

type osRuntimeStats struct{}

func (osRuntimeStats) sample() (uint64, uint64, float64) {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return readRSSBytes(stats.Sys), stats.HeapAlloc, processCPUSeconds()
}

func readRSSBytes(fallback uint64) uint64 {
	data, err := os.ReadFile("/proc/self/statm")
	if err == nil {
		if rss, ok := parseStatmRSS(string(data), uint64(os.Getpagesize())); ok {
			return rss
		}
	}
	return fallback
}

// parseStatmRSS reads the resident-page count (field 2) from /proc/self/statm.
func parseStatmRSS(contents string, pageSize uint64) (uint64, bool) {
	fields := strings.Fields(contents)
	if len(fields) < 2 || pageSize == 0 {
		return 0, false
	}
	pages, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0, false
	}
	if pages > ^uint64(0)/pageSize {
		return 0, false
	}
	return pages * pageSize, true
}

// processName maps the Go env onto the TS process labels the admin page reads:
// workers report as <prefix>.worker, the supervisor as cron.index. The TS
// baseline also emits event_loop_p99_ms from monitorEventLoopDelay; Go has no
// event loop, so that gauge is intentionally not fabricated here.
func processName(env *platform.Env) string {
	if env == nil {
		return "unknown.worker"
	}
	name := strings.TrimSpace(env.Name)
	prefix := strings.TrimSpace(env.Prefix)
	if name == "cron_supervisor" || name == "cron-supervisor" || name == "supervisor" {
		return "cron.index"
	}
	base := prefix
	if base == "" {
		base = name
	}
	if base == "" {
		return "unknown.worker"
	}
	if base == "cron.index" || base == "cron_index" {
		return "cron.index"
	}
	base = normalizeRuntimePrefix(base)
	if strings.HasSuffix(base, ".worker") {
		return base
	}
	return base + ".worker"
}

// normalizeRuntimePrefix preserves the two baseline hyphenated runtime
// prefixes (their dist entry names keep hyphens) while normal worker prefixes
// and name fallbacks use underscores.
func normalizeRuntimePrefix(base string) string {
	switch base {
	case "roulette-actions", "activation-reminder", "roulette-actions.worker", "activation-reminder.worker":
		return base
	default:
		return strings.ReplaceAll(base, "-", "_")
	}
}

func (t *telemetry) sampleRuntimeAt(now time.Time) {
	if t == nil || !t.enabled {
		return
	}
	at := now.UnixMilli()
	source := t.runtimeStats
	if source == nil {
		source = osRuntimeStats{}
	}
	rss, heap, cpuSeconds := source.sample()
	t.observeAt("runtime", t.processName+".rss_bytes", float64(rss), "ok", "", at)
	t.observeAt("runtime", t.processName+".heap_bytes", float64(heap), "ok", "", at)

	t.runtimeMu.Lock()
	cores := 0.0
	if t.hasCPU && now.After(t.lastCPUAt) {
		elapsed := now.Sub(t.lastCPUAt).Seconds()
		delta := cpuSeconds - t.lastCPUSeconds
		if elapsed > 0 && delta >= 0 && finiteNumber(delta) {
			cores = delta / elapsed
		}
	}
	t.lastCPUAt = now
	t.lastCPUSeconds = cpuSeconds
	t.hasCPU = true
	t.runtimeMu.Unlock()

	t.observeAt("runtime", t.processName+".cpu_cores", cores, "ok", "", at)
	t.observeAt("runtime", t.processName+".telemetry_dropped", float64(t.dropped.Load()), "ok", "", at)
}
