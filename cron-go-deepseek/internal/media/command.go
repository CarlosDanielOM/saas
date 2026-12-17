package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"
)

const (
	// DefaultMaxCommandOutputBytes bounds the retained tail of generic
	// command stdout and stderr (matching the TypeScript 2 MiB ffprobe cap).
	DefaultMaxCommandOutputBytes = 2 * 1024 * 1024
	// commandErrorStderrBytes is the stderr tail shown in bounded errors; the
	// VOD runner uses the last 500 bytes of stderr.
	commandErrorStderrBytes = 500
)

// CommandFunc is the injectable process runner shape. Command implements it.
type CommandFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

// CommandError is returned when a process exits with a non-zero status. Its
// error string is bounded and never includes the command's arguments. Stderr
// holds a bounded tail and is valid Go bytes; callers should use TailUTF8 when
// formatting user-visible text.
type CommandError struct {
	Name     string
	ExitCode int
	Signal   string
	Stderr   []byte
	Err      error
}

func (e *CommandError) Error() string {
	description := fmt.Sprintf("%d", e.ExitCode)
	if e.Signal != "" {
		description = e.Signal
	}
	tail := strings.TrimSpace(TailUTF8(e.Stderr, commandErrorStderrBytes))
	if tail == "" {
		return fmt.Sprintf("%s exited (%s)", e.Name, description)
	}
	return fmt.Sprintf("%s exited (%s): %s", e.Name, description, tail)
}

func (e *CommandError) Unwrap() error { return e.Err }

// TailUTF8 returns at most maxBytes of the end of data as valid UTF-8. When
// truncating, a split multibyte rune at the start of the suffix is skipped.
func TailUTF8(data []byte, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(data) <= maxBytes {
		return strings.ToValidUTF8(string(data), "\uFFFD")
	}
	start := len(data) - maxBytes
	for start < len(data) && !utf8.RuneStart(data[start]) {
		start++
	}
	return strings.ToValidUTF8(string(data[start:]), "\uFFFD")
}

type tailBuffer struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func newTailBuffer(limit int) *tailBuffer {
	if limit < 0 {
		limit = 0
	}
	return &tailBuffer{limit: limit}
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit == 0 || len(p) == 0 {
		return len(p), nil
	}
	if len(p) >= b.limit {
		b.buf = append(b.buf[:0], p[len(p)-b.limit:]...)
		return len(p), nil
	}
	if len(b.buf)+len(p) > b.limit {
		drop := len(b.buf) + len(p) - b.limit
		copy(b.buf, b.buf[drop:])
		b.buf = b.buf[:len(b.buf)-drop]
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *tailBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]byte, len(b.buf))
	copy(out, b.buf)
	return out
}

// contextCause returns the cancellation cause when ctx is done, else nil.
func contextCause(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if ctx.Err() == nil {
		return nil
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return ctx.Err()
}

type commandOptions struct {
	name        string
	args        []string
	env         []string
	stdoutLimit int
	stderrLimit int
}

// Command runs name with args directly (never through a shell), with no
// terminal input, bounded stdout and stderr tails (the last
// DefaultMaxCommandOutputBytes bytes of each), and kills the whole child
// process group when ctx is canceled. On a non-zero exit it returns a
// *CommandError carrying the bounded stderr; on cancellation it returns the
// context cause after the process has exited.
func Command(ctx context.Context, name string, args ...string) ([]byte, error) {
	stdout, _, err := runCommand(ctx, commandOptions{
		name:        name,
		args:        args,
		stdoutLimit: DefaultMaxCommandOutputBytes,
		stderrLimit: DefaultMaxCommandOutputBytes,
	})
	return stdout, err
}

func runCommand(ctx context.Context, opts commandOptions) ([]byte, *tailBuffer, error) {
	if opts.name == "" {
		return nil, newTailBuffer(0), errors.New("media: empty command name")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	stdout := newTailBuffer(opts.stdoutLimit)
	stderr := newTailBuffer(opts.stderrLimit)
	if cause := contextCause(ctx); cause != nil {
		return nil, stderr, cause
	}
	cmd := exec.Command(opts.name, opts.args...)
	if opts.env != nil {
		cmd.Env = opts.env
	}
	err := runProcessContext(ctx, cmd, stdout, stderr)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			stderrBytes := stderr.Bytes()
			commandErr := &CommandError{
				Name:     opts.name,
				ExitCode: exitErr.ExitCode(),
				Signal:   processSignalName(exitErr),
				Stderr:   stderrBytes,
				Err:      exitErr,
			}
			return nil, stderr, commandErr
		}
		return nil, stderr, err
	}
	return stdout.Bytes(), stderr, nil
}

func processSignalName(exitErr *exec.ExitError) string {
	if exitErr == nil {
		return ""
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() {
		return ""
	}
	signal := status.Signal()
	switch signal {
	case syscall.SIGKILL:
		return "SIGKILL"
	case syscall.SIGTERM:
		return "SIGTERM"
	case syscall.SIGINT:
		return "SIGINT"
	default:
		return signal.String()
	}
}

// runProcessContext starts cmd in its own process group, connects stdin to
// /dev/null, and waits for it. On ctx cancellation it kills the process group
// and waits for the process to actually exit before returning the context
// cause. A nil stdout/stderr writer discards output to /dev/null.
func runProcessContext(ctx context.Context, cmd *exec.Cmd, stdout, stderr io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if cause := contextCause(ctx); cause != nil {
		return cause
	}
	cmd.Stdin = nil
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	for {
		select {
		case err := <-waitCh:
			return err
		default:
		}
		select {
		case err := <-waitCh:
			return err
		case <-ctx.Done():
			// Prefer an already-finished child before signalling a process group.
			select {
			case err := <-waitCh:
				return err
			default:
			}
			killProcessGroup(cmd)
			<-waitCh
			if cause := contextCause(ctx); cause != nil {
				return cause
			}
			return ctx.Err()
		}
	}
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if pid > 0 {
		if err := syscall.Kill(-pid, syscall.SIGKILL); err == nil {
			return
		}
	}
	_ = cmd.Process.Kill()
}

// callbackWriter forwards chunks to a streaming callback. A callback error
// cancels the process context with that error; the reader still drains to
// avoid blocking the child before it exits.
type callbackWriter struct {
	fn     func([]byte) error
	cancel context.CancelCauseFunc
	once   sync.Once
}

func (w *callbackWriter) Write(p []byte) (int, error) {
	if w.fn != nil {
		if err := w.fn(p); err != nil {
			w.once.Do(func() { w.cancel(err) })
			return len(p), nil
		}
	}
	return len(p), nil
}
