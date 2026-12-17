package supervisor

import (
	"errors"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"

	"dimacron/internal/registry"
)

type launchSpec struct {
	command string
	args    []string
	env     []string
}

type spawner interface {
	Spawn(launchSpec) (childProcess, error)
}

type childProcess interface {
	PID() int
	Signal(os.Signal) error
	Wait() (code int, signal string, err error)
}

func resolveWorkerLaunch(worker registry.Worker, cfg config, executable string, parentEnv []string) launchSpec {
	flags := make([]string, 0, 2)
	if cfg.dryRun {
		flags = append(flags, "--dry-run")
	}
	if cfg.once {
		flags = append(flags, "--once")
	}
	args := make([]string, 0, 1+len(flags))
	args = append(args, "--worker="+worker.Name)
	args = append(args, flags...)
	return launchSpec{
		command: executable,
		args:    args,
		env:     filterWorkerEnv(parentEnv, worker.Name),
	}
}

func filterWorkerEnv(parentEnv []string, workerName string) []string {
	values := make(map[string]string, len(parentEnv))
	for _, entry := range parentEnv {
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		values[entry[:idx]] = entry[idx+1:]
	}
	if workerName != "growth-commercial" {
		delete(values, "GROWTH_BUSINESS_KEY")
	}
	if workerName == "growth-delivery" {
		delete(values, "GROWTH_HMAC_KEY")
	} else {
		delete(values, "GROWTH_INGEST_KEY")
		if workerName != "growth-commercial" {
			delete(values, "GROWTH_URL")
		}
	}
	values["CRON_SUPERVISOR"] = "true"
	values["CRON_WORKER_NAME"] = workerName

	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, key := range keys {
		env = append(env, key+"="+values[key])
	}
	return env
}

type execSpawner struct{}

func (execSpawner) Spawn(spec launchSpec) (childProcess, error) {
	cmd := exec.Command(spec.command, spec.args...)
	cmd.Env = spec.env
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProcess{cmd: cmd}, nil
}

type execProcess struct {
	cmd *exec.Cmd
}

func (p *execProcess) PID() int {
	if p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *execProcess) Signal(sig os.Signal) error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Signal(sig)
}

func (p *execProcess) Wait() (int, string, error) {
	err := p.cmd.Wait()
	if err == nil {
		return 0, "", nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 1, signalName(status.Signal()), nil
		}
		code := exitErr.ExitCode()
		if code < 0 {
			code = 1
		}
		return code, "", nil
	}
	return 1, "", err
}

var signalNames = map[syscall.Signal]string{
	syscall.SIGHUP:    "SIGHUP",
	syscall.SIGINT:    "SIGINT",
	syscall.SIGQUIT:   "SIGQUIT",
	syscall.SIGILL:    "SIGILL",
	syscall.SIGTRAP:   "SIGTRAP",
	syscall.SIGABRT:   "SIGABRT",
	syscall.SIGBUS:    "SIGBUS",
	syscall.SIGFPE:    "SIGFPE",
	syscall.SIGKILL:   "SIGKILL",
	syscall.SIGUSR1:   "SIGUSR1",
	syscall.SIGSEGV:   "SIGSEGV",
	syscall.SIGUSR2:   "SIGUSR2",
	syscall.SIGPIPE:   "SIGPIPE",
	syscall.SIGALRM:   "SIGALRM",
	syscall.SIGTERM:   "SIGTERM",
	syscall.SIGCHLD:   "SIGCHLD",
	syscall.SIGCONT:   "SIGCONT",
	syscall.SIGSTOP:   "SIGSTOP",
	syscall.SIGTSTP:   "SIGTSTP",
	syscall.SIGTTIN:   "SIGTTIN",
	syscall.SIGTTOU:   "SIGTTOU",
	syscall.SIGURG:    "SIGURG",
	syscall.SIGXCPU:   "SIGXCPU",
	syscall.SIGXFSZ:   "SIGXFSZ",
	syscall.SIGVTALRM: "SIGVTALRM",
	syscall.SIGPROF:   "SIGPROF",
	syscall.SIGWINCH:  "SIGWINCH",
	syscall.SIGIO:     "SIGIO",
	syscall.SIGPWR:    "SIGPWR",
	syscall.SIGSYS:    "SIGSYS",
}

func signalName(sig os.Signal) string {
	if sig == nil {
		return ""
	}
	if value, ok := sig.(syscall.Signal); ok {
		if name, found := signalNames[value]; found {
			return name
		}
		return value.String()
	}
	return sig.String()
}

func workerErrorCode(err error) string {
	if err == nil {
		return "CRON_WORKER_PROCESS"
	}
	if errors.Is(err, exec.ErrNotFound) {
		return "ENOENT"
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		if code := errnoErrorCode(errno); code != "" {
			return code
		}
	}
	return "CRON_WORKER_PROCESS"
}

func errnoErrorCode(errno syscall.Errno) string {
	switch errno {
	case syscall.ENOENT:
		return "ENOENT"
	case syscall.EACCES:
		return "EACCES"
	case syscall.EPERM:
		return "EPERM"
	case syscall.ENOMEM:
		return "ENOMEM"
	case syscall.EAGAIN:
		return "EAGAIN"
	case syscall.E2BIG:
		return "E2BIG"
	case syscall.ENOEXEC:
		return "ENOEXEC"
	case syscall.EMFILE:
		return "EMFILE"
	case syscall.ENFILE:
		return "ENFILE"
	case syscall.ETXTBSY:
		return "ETXTBSY"
	case syscall.EIO:
		return "EIO"
	}
	return ""
}
