package lab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const passTimeout = 30 * time.Second
const outputLimit = 32 << 10

// Keep draining after the cap. A chatty process must neither be able to
// exhaust memory nor stall on a full pipe.
type capture struct {
	data      bytes.Buffer
	truncated bool
}

func (b *capture) Write(p []byte) (int, error) {
	n := min(len(p), outputLimit-b.data.Len())
	b.data.Write(p[:n])
	b.truncated = b.truncated || n < len(p)
	return len(p), nil
}

func (b *capture) String() string {
	if b.truncated {
		return strings.ToValidUTF8(b.data.String(), "�") + "\n[truncated]"
	}
	return b.data.String()
}

func flags(name string, args []string) ([]string, error) {
	out := []string{"--worker=" + name}
	consumer := false
	for _, arg := range args {
		switch {
		case arg == "--once", arg == "--dry-run":
		case name == "domain-events" && !consumer && strings.HasPrefix(arg, "--consumer=") && arg != "--consumer=":
			consumer = true
		default:
			return nil, errors.New("invalid lab worker argument")
		}
		out = append(out, arg)
	}
	if !slices.Contains(out, "--dry-run") && !slices.Contains(out, "--once") {
		out = append(out, "--once")
	}
	return out, nil
}

// Adopt orphaned descendants in the Linux fixture container so killing a
// worker tree does not leave zombies under the container's shell.
func subreaper() error {
	const prSetChildSubreaper = 36
	_, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0, 0, 0, 0)
	if errno != 0 {
		return fmt.Errorf("enable fixture subreaper: %w", errno)
	}
	return nil
}

// Only one binary may be in flight. Once Wait returns, any newly adopted
// direct children belong to this invocation, even after setsid/setpgid.
var invocation sync.Mutex

func children() (map[int]bool, error) {
	paths, err := filepath.Glob("/proc/self/task/*/children")
	if err != nil || len(paths) == 0 {
		return nil, errors.New("cannot enumerate fixture children")
	}
	pids := make(map[int]bool)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) { // a runtime thread exited
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, field := range strings.Fields(string(data)) {
			pid, err := strconv.Atoi(field)
			if err != nil || pid <= 1 {
				return nil, errors.New("invalid fixture child PID")
			}
			pids[pid] = true
		}
	}
	return pids, nil
}

func reapAdopted(before map[int]bool) error {
	grace := time.Now().Add(time.Second)
	deadline := grace.Add(time.Second)
	signaled := make(map[int]bool)
	for {
		current, err := children()
		if err != nil {
			return err
		}
		done := true
		for pid := range current {
			if before[pid] {
				continue
			}
			done = false
			// Check parenthood and reap this PID only. Never wait on a
			// potentially unrelated sibling or signal a reused process group.
			child, err := syscall.Wait4(pid, nil, syscall.WNOHANG, nil)
			if child > 0 || errors.Is(err, syscall.ECHILD) || errors.Is(err, syscall.EINTR) {
				continue
			}
			if err != nil {
				return err
			}
			sig := syscall.SIGTERM
			if time.Now().After(grace) {
				sig = syscall.SIGKILL
			} else if signaled[pid] {
				continue
			}
			signaled[pid] = true
			if err := syscall.Kill(pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
				return err
			}
		}
		if done {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("timed out reaping worker descendants")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func workerCommand(ctx context.Context, path string, args, vars []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = append([]string{}, vars...) // nil would inherit the runner's environment
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	// Descendants may inherit the pipes even after the direct child exits.
	cmd.WaitDelay = time.Second
	return cmd
}

// wait owns the direct child. Keep the invocation exclusive through cleanup,
// including when an observer panics inside a case.
func runCommand(ctx context.Context, cmd *exec.Cmd, wait func() error) (err error) {
	invocation.Lock()
	defer invocation.Unlock()
	before, err := children()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() {
		if cleanup := reapAdopted(before); cleanup != nil {
			err = fmt.Errorf("clean worker group: %w", cleanup)
		} else if ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	return wait()
}

func execute(ctx context.Context, path string, args, vars []string) (string, string, error) {
	cmd := workerCommand(ctx, path, args, vars)
	var stdout, stderr capture
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := runCommand(ctx, cmd, cmd.Wait)
	return stdout.String(), stderr.String(), err
}

func (s *Suite) binaryEnv(overrides map[string]string) ([]string, error) {
	if err := s.safe(); err != nil {
		return nil, err
	}
	v, err := environment(s.Name, overrides)
	if err != nil {
		return nil, err
	}
	env := make([]string, 0, len(v))
	for key, value := range v {
		env = append(env, key+"="+value)
	}
	return env, nil
}

func (s *Suite) invoke(ctx context.Context, overrides map[string]string, args ...string) (string, string, error) {
	env, err := s.binaryEnv(overrides)
	if err != nil {
		return "", "", err
	}
	// Exercise the real exporter against this suite's private Redis. Keep
	// arbitrary overrides forbidden and all other cases isolated as before.
	if (s.Name == "ai-usage-receipts" || s.Name == "ai-usage-backfill") && slices.Equal(args, []string{"--once"}) {
		if i := slices.Index(env, "OBSERVABILITY_DISABLED=true"); i >= 0 {
			env[i] = "OBSERVABILITY_DISABLED=false"
		}
	}
	argv, err := flags(s.Name, args)
	if err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	stdout, stderr, err := execute(ctx, "/app/cron", argv, env)
	var exit *exec.ExitError
	if !slices.Contains(argv, "--dry-run") && (err == nil || errors.As(err, &exit) && exit.Exited()) {
		s.ran.Store(true)
	}
	return stdout, stderr, err
}

func (s *Suite) Exec(ctx context.Context, vars map[string]string, args ...string) (string, error) {
	s.note("binary")
	stdout, stderr, err := s.invoke(ctx, vars, args...)
	return stdout + stderr, err
}

func (s *Suite) Once(ctx context.Context, vars ...map[string]string) error {
	var overrides map[string]string
	switch len(vars) {
	case 0:
	case 1:
		overrides = vars[0]
	default:
		return errors.New("Once accepts a single map of overrides")
	}
	_, err := s.Exec(ctx, overrides, "--once")
	return err
}
