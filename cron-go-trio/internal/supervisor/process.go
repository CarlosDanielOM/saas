package supervisor

import (
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"sync"
	"syscall"
)

// Process is a started child. Done closes once the child is reaped; Exit is
// valid after that.
type Process interface {
	Pid() int
	Signal(os.Signal) error
	Done() <-chan struct{}
	Exit() ExitStatus
}

// ExitStatus is how a child ended. Code follows the TS supervisor: the exit
// code, or 1 when a signal ended it; Err is a failure to wait on the child.
type ExitStatus struct {
	Code   int
	Signal string
	Err    error
}

// Launcher starts a child without blocking on it.
type Launcher func(Command) (Process, error)

type execProcess struct {
	cmd    *exec.Cmd
	done   chan struct{}
	once   sync.Once
	status ExitStatus
}

// startExec runs the child with the supervisor's stdout and stderr and no stdin.
func startExec(c Command) (Process, error) {
	cmd := &exec.Cmd{Path: c.Path, Args: append([]string{c.Path}, c.Args...), Env: c.Env,
		Stdout: os.Stdout, Stderr: os.Stderr}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &execProcess{cmd: cmd, done: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		p.once.Do(func() { p.status = exitStatus(err, cmd.ProcessState); close(p.done) })
	}()
	return p, nil
}

func (p *execProcess) Pid() int              { return p.cmd.Process.Pid }
func (p *execProcess) Done() <-chan struct{} { return p.done }
func (p *execProcess) Exit() ExitStatus      { <-p.done; return p.status }
func (p *execProcess) Signal(sig os.Signal) error {
	select {
	case <-p.done:
		return os.ErrProcessDone
	default:
		return p.cmd.Process.Signal(sig)
	}
}

func exitStatus(err error, state *os.ProcessState) ExitStatus {
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return ExitStatus{Code: 1, Err: err}
	}
	if state == nil {
		return ExitStatus{Code: 1, Err: errors.New("child state unavailable")}
	}
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return ExitStatus{Code: 1, Signal: signalName(ws.Signal())}
	}
	return ExitStatus{Code: state.ExitCode()}
}

var signalNames = map[syscall.Signal]string{
	syscall.SIGABRT: "SIGABRT", syscall.SIGBUS: "SIGBUS", syscall.SIGFPE: "SIGFPE", syscall.SIGHUP: "SIGHUP",
	syscall.SIGILL: "SIGILL", syscall.SIGINT: "SIGINT", syscall.SIGKILL: "SIGKILL", syscall.SIGPIPE: "SIGPIPE",
	syscall.SIGQUIT: "SIGQUIT", syscall.SIGSEGV: "SIGSEGV", syscall.SIGTERM: "SIGTERM", syscall.SIGTRAP: "SIGTRAP",
	syscall.SIGUSR1: "SIGUSR1", syscall.SIGUSR2: "SIGUSR2", syscall.SIGXCPU: "SIGXCPU", syscall.SIGSYS: "SIGSYS",
}

func signalName(sig syscall.Signal) string {
	if name, ok := signalNames[sig]; ok {
		return name
	}
	return "SIG" + strconv.Itoa(int(sig))
}

var errnoNames = map[syscall.Errno]string{
	syscall.ENOENT: "ENOENT", syscall.EACCES: "EACCES", syscall.EPERM: "EPERM", syscall.ENOEXEC: "ENOEXEC",
	syscall.EAGAIN: "EAGAIN", syscall.ENOMEM: "ENOMEM", syscall.E2BIG: "E2BIG", syscall.ETXTBSY: "ETXTBSY",
	syscall.EMFILE: "EMFILE", syscall.ENFILE: "ENFILE", syscall.ENOTDIR: "ENOTDIR", syscall.EISDIR: "EISDIR",
}

var codePattern = regexp.MustCompile(`^[A-Z0-9_]{1,40}$`)

// codedError lets a launcher report its own bounded error code.
type codedError interface{ Code() string }

// errorCode is the bounded code the TS supervisor logs: a known errno name,
// a launcher-supplied code that matches [A-Z0-9_]{1,40}, or a generic code.
func errorCode(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		if name, ok := errnoNames[errno]; ok {
			return name
		}
	}
	var coded codedError
	if errors.As(err, &coded) && codePattern.MatchString(coded.Code()) {
		return coded.Code()
	}
	return "CRON_WORKER_PROCESS"
}
