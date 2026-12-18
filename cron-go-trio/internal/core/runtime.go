package core

import (
	"math"
	"os"
	"runtime/metrics"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type usage struct {
	process   string
	lastTime  time.Time
	cpu       time.Duration
	latencies []uint64
}

func processName(e *Env) string {
	name := e.Vars.Get("CRON_WORKER_NAME")
	for _, arg := range e.Args {
		if value, ok := strings.CutPrefix(arg, "--worker="); ok {
			name = value
			break
		}
	}
	if name == "" {
		return "cron.index"
	}
	if name != "roulette-actions" && name != "activation-reminder" {
		name = strings.ReplaceAll(name, "-", "_")
	}
	if name == "domain_events" {
		for _, arg := range e.Args {
			if id, ok := strings.CutPrefix(arg, "--consumer="); ok && id != "" {
				return name + "." + id + ".worker"
			}
		}
	}
	return name + ".worker"
}

func cpuTime() time.Duration {
	var r syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &r) != nil {
		return 0
	}
	return time.Duration(r.Utime.Nano() + r.Stime.Nano())
}

func newUsage(e *Env) *usage {
	u := &usage{process: processName(e), lastTime: e.Clock.Now(), cpu: cpuTime()}
	u.sample()
	return u
}

// Go has no JS event loop. Use the interval's runnable goroutine scheduling
// latency for the corresponding process health indicator.
func (u *usage) sample() (heap uint64, p99 float64) {
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}, {Name: "/sched/latencies:seconds"}}
	metrics.Read(s)
	h := s[1].Value.Float64Histogram()
	prev := u.latencies
	u.latencies = append([]uint64(nil), h.Counts...)
	heap = s[0].Value.Uint64()
	return heap, schedulerP99(h, prev)
}

func schedulerP99(h *metrics.Float64Histogram, prev []uint64) float64 {
	if len(prev) != len(h.Counts) {
		return 0
	}
	var total, seen uint64
	for i, n := range h.Counts {
		total += n - prev[i]
	}
	if total == 0 {
		return 0
	}
	for i, n := range h.Counts {
		seen += n - prev[i]
		if seen >= total-total/100 {
			bound := h.Buckets[i+1]
			if math.IsInf(bound, 1) {
				// The overflow bucket has no finite upper estimate. Its
				// lower edge is the minimum latency we know was observed.
				bound = h.Buckets[i]
			}
			return max(0, bound*1000)
		}
	}
	return 0
}

func (u *usage) record(t *telemetry) {
	now, cpu := t.env.Clock.Now(), cpuTime()
	add := func(name string, v float64) { t.Observe("runtime", u.process+"."+name, v, "") }
	if b, err := os.ReadFile("/proc/self/statm"); err == nil {
		if fields := strings.Fields(string(b)); len(fields) > 1 {
			if rss, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				add("rss_bytes", float64(rss)*float64(os.Getpagesize()))
			}
		}
	}
	heap, p99 := u.sample()
	add("heap_bytes", float64(heap))
	if elapsed := now.Sub(u.lastTime); elapsed > 0 {
		add("cpu_cores", float64(cpu-u.cpu)/float64(elapsed))
	}
	u.lastTime, u.cpu = now, cpu
	add("event_loop_p99_ms", p99)
	add("telemetry_dropped", float64(t.dropped.Load()))
}
