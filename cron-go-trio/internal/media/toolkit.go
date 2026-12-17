package media

import (
	"os"
	"syscall"

	"dimacron/internal/core"
)

// Toolkit bundles media command execution, probing, encoding, VOD clip helpers,
// orphan cleanup, and host pressure inspection around a process core.Env.
type Toolkit struct {
	env      *core.Env
	clock    core.Clock
	tracker  *ProcessTracker
	runner   Runner
	procRoot string
	euid     func() int
	killPID  func(pid int) error
}

// Option customizes a Toolkit instance.
type Option func(*Toolkit)

// WithRunner replaces the command Runner (for offline tests).
func WithRunner(r Runner) Option {
	return func(t *Toolkit) {
		if r != nil {
			t.runner = r
		}
	}
}

// WithClock overrides the clock used by probing and command timeouts.
func WithClock(c core.Clock) Option {
	return func(t *Toolkit) {
		if c != nil {
			t.clock = c
		}
	}
}

// WithProcRoot overrides "/proc" for host pressure and orphan process scans.
func WithProcRoot(root string) Option {
	return func(t *Toolkit) {
		if root != "" {
			t.procRoot = root
		}
	}
}

// WithEUID overrides os.Geteuid for orphan process scans.
func WithEUID(fn func() int) Option {
	return func(t *Toolkit) {
		if fn != nil {
			t.euid = fn
		}
	}
}

// WithKillFunc overrides syscall.Kill(pid, SIGKILL) for orphan process scans.
func WithKillFunc(fn func(pid int) error) Option {
	return func(t *Toolkit) {
		if fn != nil {
			t.killPID = fn
		}
	}
}

// New constructs a process-local Toolkit bound to env. No I/O, processes, or
// connections are started during New.
func New(env *core.Env, opts ...Option) *Toolkit {
	var clk core.Clock = core.RealClock{}
	if env != nil && env.Clock != nil {
		clk = env.Clock
	}
	tracker := NewProcessTracker()
	t := &Toolkit{
		env:      env,
		clock:    clk,
		tracker:  tracker,
		procRoot: "/proc",
		euid:     os.Geteuid,
		killPID: func(pid int) error {
			return syscall.Kill(pid, syscall.SIGKILL)
		},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(t)
		}
	}
	if t.runner == nil {
		t.runner = NewExecRunner(env, t.clock, t.tracker)
	}
	return t
}

// Runner returns the active command runner.
func (t *Toolkit) Runner() Runner {
	return t.runner
}

// ActiveProcesses returns live child process groups tracked by the default runner.
func (t *Toolkit) ActiveProcesses() []TrackedProcess {
	return t.tracker.Active()
}

// KillActiveProcesses force-kills all live child process groups tracked by the default runner.
func (t *Toolkit) KillActiveProcesses() error {
	return t.tracker.KillAll()
}
