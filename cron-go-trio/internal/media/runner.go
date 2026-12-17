package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"dimacron/internal/core"
)

// CommandSpec describes a single external media command invocation.
type CommandSpec struct {
	Name           string
	Args           []string
	Env            []string
	Timeout        time.Duration
	MaxStdoutBytes int64
	TailStdout     bool
	MaxStderrBytes int64
	OutputPath     string
	MaxOutputBytes int64
	PollInterval   time.Duration
	OnStdout       func([]byte) error
}

// CommandResult holds the bounded output of a completed command.
type CommandResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// Runner executes external media commands without a shell.
type Runner interface {
	Run(ctx context.Context, spec CommandSpec) (CommandResult, error)
}

// TrackedProcess records a live child process group owned by ExecRunner.
type TrackedProcess struct {
	PID       int
	PGID      int
	Command   string
	StartedAt time.Time
}

// ProcessTracker tracks active process groups spawned by ExecRunner so callers
// can inspect or force-terminate live children during shutdown.
type ProcessTracker struct {
	mu      sync.Mutex
	active  map[int]TrackedProcess
	killPG  func(pgid int) error
	killPID func(pid int) error
}

// NewProcessTracker creates an empty tracker using SIGKILL for process groups.
func NewProcessTracker() *ProcessTracker {
	return &ProcessTracker{
		active: make(map[int]TrackedProcess),
		killPG: func(pgid int) error {
			return syscall.Kill(-pgid, syscall.SIGKILL)
		},
		killPID: func(pid int) error {
			return syscall.Kill(pid, syscall.SIGKILL)
		},
	}
}

func (pt *ProcessTracker) track(proc TrackedProcess) {
	if pt == nil {
		return
	}
	pt.mu.Lock()
	pt.active[proc.PID] = proc
	pt.mu.Unlock()
}

func (pt *ProcessTracker) untrack(pid int) {
	if pt == nil {
		return
	}
	pt.mu.Lock()
	delete(pt.active, pid)
	pt.mu.Unlock()
}

// Active returns a snapshot of currently tracked live processes.
func (pt *ProcessTracker) Active() []TrackedProcess {
	if pt == nil {
		return nil
	}
	pt.mu.Lock()
	defer pt.mu.Unlock()
	out := make([]TrackedProcess, 0, len(pt.active))
	for _, proc := range pt.active {
		out = append(out, proc)
	}
	return out
}

// KillAll sends SIGKILL to every tracked process group. ESRCH is ignored.
func (pt *ProcessTracker) KillAll() error {
	if pt == nil {
		return nil
	}
	procs := pt.Active()
	var errs []error
	for _, proc := range procs {
		if err := pt.killProcessGroup(proc.PID, proc.PGID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (pt *ProcessTracker) killProcessGroup(pid, pgid int) error {
	if pgid <= 0 {
		pgid = pid
	}
	err := pt.killPG(pgid)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	// Fall back to direct PID kill if signaling the process group failed.
	pidErr := pt.killPID(pid)
	if pidErr == nil || errors.Is(pidErr, syscall.ESRCH) {
		return nil
	}
	return errors.Join(err, pidErr)
}

// ExecRunner executes OS media commands in isolated process groups with bounded
// output buffers, cancellation, timeout, and optional output-size enforcement.
type ExecRunner struct {
	env     *core.Env
	clock   core.Clock
	tracker *ProcessTracker
}

// NewExecRunner constructs an ExecRunner bound to env, clock, and tracker.
func NewExecRunner(env *core.Env, clock core.Clock, tracker *ProcessTracker) *ExecRunner {
	if clock == nil {
		if env != nil && env.Clock != nil {
			clock = env.Clock
		} else {
			clock = core.RealClock{}
		}
	}
	if tracker == nil {
		tracker = NewProcessTracker()
	}
	return &ExecRunner{
		env:     env,
		clock:   clock,
		tracker: tracker,
	}
}

// Run executes spec directly without a shell, isolating the child in its own
// process group (Setpgid: true). Cancellation, timeout, output byte limits, or
// streaming callback errors SIGKILL the entire process group and wait for exit.
func (r *ExecRunner) Run(ctx context.Context, spec CommandSpec) (CommandResult, error) {
	if r.env != nil && r.env.HasArg("--dry-run") {
		return CommandResult{}, core.ErrDryRun
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return CommandResult{}, err
	}
	if spec.Name == "" {
		return CommandResult{}, errors.New("media command name is required")
	}

	cmd := exec.Command(spec.Name, spec.Args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdin = nil
	if spec.Env != nil {
		cmd.Env = slices.Clone(spec.Env)
	}

	var (
		stdoutPipe io.ReadCloser
		err        error
	)
	captureStdout := spec.OnStdout != nil || spec.MaxStdoutBytes >= 0
	if captureStdout {
		stdoutPipe, err = cmd.StdoutPipe()
		if err != nil {
			return CommandResult{}, err
		}
	}

	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return CommandResult{}, err
	}

	if err := cmd.Start(); err != nil {
		return CommandResult{}, err
	}

	pid := cmd.Process.Pid
	r.tracker.track(TrackedProcess{
		PID:       pid,
		PGID:      pid,
		Command:   spec.Name,
		StartedAt: r.clock.Now(),
	})
	defer r.tracker.untrack(pid)

	var (
		killMu sync.Mutex
		killed bool
		reason error
	)
	kill := func(cause error) {
		killMu.Lock()
		if killed {
			killMu.Unlock()
			return
		}
		killed = true
		reason = cause
		killMu.Unlock()
		_ = r.tracker.killProcessGroup(pid, pid)
	}

	stderrLimit := spec.MaxStderrBytes
	if stderrLimit <= 0 {
		stderrLimit = defaultMaxStderrBytes
	}
	stderrBuf := newTailBuffer(int(stderrLimit))

	var (
		stdoutTail *tailBuffer
		stdoutBuf  bytes.Buffer
		ioWG       sync.WaitGroup
	)
	ioWG.Add(1)
	go func() {
		defer ioWG.Done()
		_, _ = io.Copy(stderrBuf, stderrPipe)
	}()

	if captureStdout {
		stdoutLimit := spec.MaxStdoutBytes
		if stdoutLimit == 0 {
			stdoutLimit = defaultMaxStdoutBytes
		}
		if spec.OnStdout == nil && spec.TailStdout {
			stdoutTail = newTailBuffer(int(stdoutLimit))
		}
		ioWG.Add(1)
		go func() {
			defer ioWG.Done()
			if spec.OnStdout != nil {
				buf := make([]byte, 32*1024)
				for {
					n, rerr := stdoutPipe.Read(buf)
					if n > 0 {
						chunk := slices.Clone(buf[:n])
						if cbErr := spec.OnStdout(chunk); cbErr != nil {
							kill(cbErr)
							_, _ = io.Copy(io.Discard, stdoutPipe)
							return
						}
					}
					if rerr != nil {
						return
					}
				}
			}
			if stdoutTail != nil {
				_, _ = io.Copy(stdoutTail, stdoutPipe)
				return
			}
			buf := make([]byte, 32*1024)
			var total int64
			for {
				n, rerr := stdoutPipe.Read(buf)
				if n > 0 {
					total += int64(n)
					if total > stdoutLimit {
						kill(&CommandError{Kind: ErrKindOutputOverflow, Command: spec.Name})
						_, _ = io.Copy(io.Discard, stdoutPipe)
						return
					}
					_, _ = stdoutBuf.Write(buf[:n])
				}
				if rerr != nil {
					return
				}
			}
		}()
	}

	done := make(chan struct{})
	var watchWG sync.WaitGroup
	watchWG.Add(1)
	go func() {
		defer watchWG.Done()
		var timeoutCh <-chan time.Time
		if spec.Timeout > 0 {
			timeoutCh = r.clock.After(spec.Timeout)
		}
		var (
			ticker *time.Ticker
			tickCh <-chan time.Time
			maxOut int64
		)
		if spec.OutputPath != "" {
			poll := spec.PollInterval
			if poll <= 0 {
				poll = defaultPollInterval
			}
			maxOut = spec.MaxOutputBytes
			if maxOut <= 0 {
				maxOut = MaxOutputBytes
			}
			ticker = time.NewTicker(poll)
			tickCh = ticker.C
			defer ticker.Stop()
		}
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				kill(ctx.Err())
				return
			case <-timeoutCh:
				kill(&CommandError{Kind: ErrKindTimeout, Command: spec.Name, Timeout: spec.Timeout})
				return
			case <-tickCh:
				info, statErr := os.Stat(spec.OutputPath)
				if statErr == nil {
					if info.Size() > maxOut {
						kill(&CommandError{Kind: ErrKindOutputLimit, Command: spec.Name})
						return
					}
				} else if !errors.Is(statErr, os.ErrNotExist) {
					kill(statErr)
					return
				}
			}
		}
	}()

	ioWG.Wait()
	waitErr := cmd.Wait()
	close(done)
	watchWG.Wait()

	var stdoutBytes []byte
	if stdoutTail != nil {
		stdoutBytes = stdoutTail.Bytes()
	} else if captureStdout && spec.OnStdout == nil {
		stdoutBytes = stdoutBuf.Bytes()
	}
	stderrBytes := stderrBuf.Bytes()
	res := CommandResult{Stdout: stdoutBytes, Stderr: stderrBytes}

	killMu.Lock()
	killErr := reason
	killMu.Unlock()
	if killErr != nil {
		var cmdErr *CommandError
		if errors.As(killErr, &cmdErr) && cmdErr.Stderr == "" {
			cmdErr.Stderr = strings.TrimSpace(string(stderrBytes))
		}
		return res, killErr
	}

	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			stderrStr := strings.TrimSpace(string(stderrBytes))
			if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				res.ExitCode = -1
				return res, &CommandError{
					Kind:     ErrKindExit,
					Command:  spec.Name,
					ExitCode: -1,
					Signal:   ws.Signal().String(),
					Stderr:   stderrStr,
					Err:      waitErr,
				}
			}
			res.ExitCode = exitErr.ExitCode()
			return res, &CommandError{
				Kind:     ErrKindExit,
				Command:  spec.Name,
				ExitCode: exitErr.ExitCode(),
				Stderr:   stderrStr,
				Err:      waitErr,
			}
		}
		return res, waitErr
	}

	if spec.OutputPath != "" {
		maxOut := spec.MaxOutputBytes
		if maxOut <= 0 {
			maxOut = MaxOutputBytes
		}
		info, statErr := os.Stat(spec.OutputPath)
		if statErr != nil {
			return res, statErr
		}
		if info.Size() > maxOut {
			return res, &CommandError{Kind: ErrKindOutputLimit, Command: spec.Name}
		}
	}

	return res, nil
}

// WithEnvVar returns a cloned environment slice with key=value set (replacing
// any existing entries for key).
func WithEnvVar(base []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(base)+1)
	replaced := false
	for _, entry := range base {
		if strings.HasPrefix(entry, prefix) {
			if !replaced {
				out = append(out, prefix+value)
				replaced = true
			}
			continue
		}
		out = append(out, entry)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}

// MediaChildEnv returns base (or os.Environ() when base is nil) with
// DIMA_MEDIA_OPTIMIZE_CHILD=1 set.
func MediaChildEnv(base []string) []string {
	if base == nil {
		base = os.Environ()
	}
	return WithEnvVar(base, ChildMarkerKey, ChildMarkerVal)
}

// EncodeTimeout computes the ffmpeg encode timeout: 8x runtime bounded to [2m, 20m].
func EncodeTimeout(durationSec *float64) time.Duration {
	sec := 0.0
	if durationSec != nil && !math.IsNaN(*durationSec) && !math.IsInf(*durationSec, 0) {
		sec = *durationSec
	}
	ms := math.Min(20*60_000, math.Max(120_000, 8000*sec))
	return time.Duration(ms) * time.Millisecond
}

// RunFFmpeg executes nice -n 10 ffmpeg with the shared worker bounds,
// DIMA_MEDIA_OPTIMIZE_CHILD=1 marker, and optional output byte limit.
func (t *Toolkit) RunFFmpeg(ctx context.Context, args []string, opts FFmpegOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fullArgs := make([]string, 0, 12+len(args))
	fullArgs = append(fullArgs,
		"-n", "10", "ffmpeg",
		"-nostdin", "-hide_banner", "-v", "error",
		"-filter_threads", "2", "-filter_complex_threads", "2",
	)
	fullArgs = append(fullArgs, args...)

	maxStdout := int64(-1) // ignore stdout unless streaming callback is provided
	if opts.OnStdout != nil {
		maxStdout = 0
	}
	maxOut := opts.MaxOutputBytes
	if maxOut <= 0 && opts.OutputPath != "" {
		maxOut = MaxOutputBytes
	}

	_, err := t.runner.Run(ctx, CommandSpec{
		Name:           "nice",
		Args:           fullArgs,
		Env:            MediaChildEnv(nil),
		Timeout:        opts.Timeout,
		MaxStdoutBytes: maxStdout,
		MaxStderrBytes: defaultMaxStderrBytes,
		OutputPath:     opts.OutputPath,
		MaxOutputBytes: maxOut,
		PollInterval:   opts.PollInterval,
		OnStdout:       opts.OnStdout,
	})
	if err == nil {
		if opts.OutputPath != "" {
			info, statErr := os.Stat(opts.OutputPath)
			if statErr != nil {
				return statErr
			}
			if info.Size() > maxOut {
				return &CommandError{Kind: ErrKindOutputLimit, Command: "ffmpeg"}
			}
		}
		return nil
	}
	var cmdErr *CommandError
	if errors.As(err, &cmdErr) {
		switch cmdErr.Kind {
		case ErrKindTimeout:
			return &CommandError{
				Kind:    ErrKindTimeout,
				Command: "ffmpeg",
				Timeout: cmdErr.Timeout,
				Stderr:  cmdErr.Stderr,
				Err:     cmdErr.Err,
			}
		case ErrKindOutputLimit:
			return &CommandError{
				Kind:    ErrKindOutputLimit,
				Command: "ffmpeg",
				Stderr:  cmdErr.Stderr,
				Err:     cmdErr.Err,
			}
		case ErrKindExit:
			return &CommandError{
				Kind:     ErrKindExit,
				Command:  "ffmpeg",
				ExitCode: cmdErr.ExitCode,
				Signal:   cmdErr.Signal,
				Stderr:   cmdErr.Stderr,
				Err:      cmdErr.Err,
			}
		}
	}
	return err
}

func formatFFmpegError(command string, err error) error {
	if err == nil {
		return nil
	}
	var cmdErr *CommandError
	if errors.As(err, &cmdErr) && cmdErr.Kind == ErrKindExit {
		tail := string(trimUTF8Tail([]byte(cmdErr.Stderr), 500))
		return fmt.Errorf("%s exited with code %d. %s", command, cmdErr.ExitCode, tail)
	}
	return err
}
