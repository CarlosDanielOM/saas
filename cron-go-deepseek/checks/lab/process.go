package lab

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// limitedBuffer keeps at most limit bytes while continuously draining writes so
// the child cannot block on a full pipe. Bytes past the limit are discarded and
// flagged as truncated.
type limitedBuffer struct {
	mu        sync.Mutex
	buf       []byte
	limit     int
	truncated bool
}

func newLimitedBuffer(limit int) *limitedBuffer {
	if limit < 0 {
		limit = 0
	}
	return &limitedBuffer{limit: limit}
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.limit - len(b.buf)
	if remaining > 0 {
		take := len(p)
		if take > remaining {
			take = remaining
		}
		b.buf = append(b.buf, p[:take]...)
	}
	if len(p) > remaining {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

func (b *limitedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

func killProcessGroup(pid int) error {
	if pid <= 1 {
		return fmt.Errorf("refusing to signal process group %d", pid)
	}
	return syscall.Kill(-pid, syscall.SIGKILL)
}

// runProcess executes one child in its own process group with a bounded
// timeout, bounded output and no inherited environment or stdin.
func runProcess(parent context.Context, binary, worker string, args []string, env map[string]string, timeout time.Duration, maxOutput int) (Result, error) {
	return runProcessObserved(parent, binary, worker, args, env, timeout, maxOutput, nil)
}

// runProcessObserved is runProcess with an optional callback invoked only after
// cmd.Start succeeds. Failed launches never invoke the callback.
func runProcessObserved(parent context.Context, binary, worker string, args []string, env map[string]string, timeout time.Duration, maxOutput int, onStarted func()) (Result, error) {
	res := Result{
		Worker:   worker,
		Args:     append([]string(nil), args...),
		ExitCode: -1,
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = envList(env)
	cmd.Stdin = nil // /dev/null
	stdout := newLimitedBuffer(maxOutput)
	stderr := newLimitedBuffer(maxOutput)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := killProcessGroup(cmd.Process.Pid)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}

	started := time.Now()
	err := cmd.Start()
	if err != nil {
		res.Duration = time.Since(started)
		res.Stdout = stdout.String()
		res.Stderr = stderr.String()
		res.TruncatedStdout = stdout.Truncated()
		res.TruncatedStderr = stderr.Truncated()
		return res, fmt.Errorf("start %s: %w", binary, err)
	}
	if onStarted != nil {
		onStarted()
	}

	waitErr := cmd.Wait()
	res.Duration = time.Since(started)
	res.Stdout = stdout.String()
	res.Stderr = stderr.String()
	res.TruncatedStdout = stdout.Truncated()
	res.TruncatedStderr = stderr.Truncated()
	if cmd.Process != nil {
		// Remove any descendants left in the child's process group so sequential
		// tests start from a clean process set. ESRCH means the group is gone.
		_ = killProcessGroup(cmd.Process.Pid)
	}

	var exitErr *exec.ExitError
	if waitErr == nil {
		res.ExitCode = 0
	} else if errors.As(waitErr, &exitErr) {
		res.ExitCode = exitErr.ExitCode()
	}

	if parentErr := parent.Err(); parentErr != nil {
		return res, fmt.Errorf("worker %s: %w", worker, parentErr)
	}
	if waitErr == nil {
		return res, nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		if res.ExitCode == 0 {
			res.ExitCode = -1
		}
		return res, fmt.Errorf("%w after %s (worker %s)", ErrTimeout, timeout, worker)
	}
	if errors.As(waitErr, &exitErr) {
		// Nonzero exit is a test-observable result, not a framework error.
		return res, nil
	}
	res.ExitCode = -1
	return res, fmt.Errorf("wait worker %s: %w", worker, waitErr)
}
