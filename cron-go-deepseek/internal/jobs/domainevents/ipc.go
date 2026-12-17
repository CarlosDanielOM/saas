package domainevents

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"dimacron/internal/platform"
)

const (
	childRoleEnv   = "DIMACRON_DOMAIN_EVENTS_CHILD"
	childIPCFDEnv  = "DIMACRON_DOMAIN_EVENTS_IPC_FD"
	childRoleValue = "1"
)

func setEnvironment(entries []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(entries)+1)
	for _, entry := range entries {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, prefix+value)
}

// spawnChildProcess re-executes this binary as one persistent supervised
// consumer with an inherited socketpair on fd 3.
func spawnChildProcess(env *platform.Env, cfg Config, once bool, consumer string) (DomainEventChild, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, err
	}
	// ExtraFiles duplicates the child end onto fd 3 after exec, so neither
	// socket end may leak into the child at its original descriptor.
	syscall.CloseOnExec(fds[0])
	syscall.CloseOnExec(fds[1])
	parentFile := os.NewFile(uintptr(fds[0]), "domain-events-ipc-parent")
	childFile := os.NewFile(uintptr(fds[1]), "domain-events-ipc-child")
	if parentFile == nil || childFile == nil {
		if parentFile != nil {
			_ = parentFile.Close()
		}
		if childFile != nil {
			_ = childFile.Close()
		}
		return nil, errors.New("unable to create consumer IPC channel")
	}
	args := []string{"--worker=" + workerName, "--consumer=" + consumer}
	if once {
		args = append(args, "--once")
	}
	cmd := exec.Command(executable, args...)
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = []*os.File{childFile}
	childEnv := os.Environ()
	childEnv = setEnvironment(childEnv, "CRON_SUPERVISOR", "true")
	childEnv = setEnvironment(childEnv, "CRON_WORKER_NAME", workerName)
	childEnv = setEnvironment(childEnv, childRoleEnv, childRoleValue)
	childEnv = setEnvironment(childEnv, childIPCFDEnv, "3")
	cmd.Env = childEnv
	if err := cmd.Start(); err != nil {
		_ = parentFile.Close()
		_ = childFile.Close()
		return nil, err
	}
	_ = childFile.Close()
	return newProcessChild(cmd, parentFile), nil
}

type processChild struct {
	mu        sync.Mutex
	cmd       *exec.Cmd
	file      *os.File
	writeMu   sync.Mutex
	ready     chan struct{}
	readyOnce sync.Once
	readDone  chan struct{}
	onMessage func(ChildMessage)
	onError   func(error)
	onExit    func(ChildExit)
}

func newProcessChild(cmd *exec.Cmd, file *os.File) *processChild {
	child := &processChild{
		cmd:      cmd,
		file:     file,
		ready:    make(chan struct{}),
		readDone: make(chan struct{}),
	}
	go child.readLoop()
	go child.waitLoop()
	return child
}

func (p *processChild) OnMessage(handler func(ChildMessage)) {
	p.mu.Lock()
	p.onMessage = handler
	p.mu.Unlock()
}

func (p *processChild) OnError(handler func(error)) {
	p.mu.Lock()
	p.onError = handler
	p.mu.Unlock()
}

func (p *processChild) OnExit(handler func(ChildExit)) {
	p.mu.Lock()
	p.onExit = handler
	p.mu.Unlock()
	p.readyOnce.Do(func() { close(p.ready) })
}

// readLoop owns closing the socket. It decodes until EOF so every frame the
// child wrote before exiting is delivered before waitLoop announces OnExit.
func (p *processChild) readLoop() {
	defer close(p.readDone)
	defer func() { _ = p.file.Close() }()
	<-p.ready
	decoder := json.NewDecoder(p.file)
	for {
		var message ChildMessage
		if err := decoder.Decode(&message); err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) {
				p.mu.Lock()
				handler := p.onError
				p.mu.Unlock()
				if handler != nil {
					handler(err)
				}
			}
			return
		}
		p.mu.Lock()
		handler := p.onMessage
		p.mu.Unlock()
		if handler != nil {
			handler(message)
		}
	}
}

func (p *processChild) waitLoop() {
	err := p.cmd.Wait()
	exit := ChildExit{Code: 0}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exit.Code = exitErr.ExitCode()
			if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				exit.Code = -1
				exit.Signal = status.Signal().String()
			}
		} else {
			exit.Code = -1
		}
	}
	<-p.ready
	// Wait for the read loop to drain buffered final frames and close the
	// socket before reporting the exit to the supervisor.
	<-p.readDone
	p.mu.Lock()
	handler := p.onExit
	p.mu.Unlock()
	if handler != nil {
		handler(exit)
	}
}

func (p *processChild) SendWake(callback func(error)) bool {
	payload, err := json.Marshal(ChildMessage{Type: "wake"})
	if err == nil {
		payload = append(payload, '\n')
		p.writeMu.Lock()
		_, err = p.file.Write(payload)
		p.writeMu.Unlock()
	}
	if callback != nil {
		callback(err)
	}
	return err == nil
}

func (p *processChild) Kill(signal string) bool {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return false
	}
	var selected os.Signal = syscall.SIGKILL
	switch signal {
	case "SIGTERM":
		selected = syscall.SIGTERM
	case "SIGKILL":
		selected = syscall.SIGKILL
	case "SIGINT":
		selected = syscall.SIGINT
	}
	return p.cmd.Process.Signal(selected) == nil
}

type childIPC struct {
	file      *os.File
	writeMu   sync.Mutex
	closing   atomic.Bool
	closeOnce sync.Once
}

func openChildIPC(env *platform.Env) (*childIPC, error) {
	vars := platform.VarsOf(env)
	if vars.Get(childRoleEnv) != childRoleValue {
		return nil, errors.New("--consumer requires a supervised IPC child")
	}
	raw := vars.Get(childIPCFDEnv)
	fd, err := strconv.Atoi(raw)
	if err != nil || fd < 3 {
		return nil, errors.New("--consumer requires a supervised IPC child")
	}
	file := os.NewFile(uintptr(fd), "domain-events-ipc")
	if file == nil {
		return nil, errors.New("--consumer requires a supervised IPC child")
	}
	return &childIPC{file: file}, nil
}

func (c *childIPC) Send(message ChildMessage) error {
	payload, err := json.Marshal(message)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.file.Write(payload)
	return err
}

func (c *childIPC) StartReading(signal *PollSignal, onDisconnect func()) {
	go func() {
		decoder := json.NewDecoder(c.file)
		for {
			var message ChildMessage
			if err := decoder.Decode(&message); err != nil {
				if !c.closing.Load() && onDisconnect != nil {
					onDisconnect()
				}
				return
			}
			if message.Type == "wake" && signal != nil {
				signal.Wake()
			}
		}
	}()
}

func (c *childIPC) Close() {
	c.closing.Store(true)
	c.closeOnce.Do(func() { _ = c.file.Close() })
}

// PollSignal is the per-loop wake latch: hints arriving during work or just
// before Wait survive until the next poll, bursts coalesce and waits fall back
// to the interval independently of Redis.
type PollSignal struct {
	mu      sync.Mutex
	pending bool
	stopped bool
	finish  chan struct{}
}

// NewPollSignal creates an empty latch.
func NewPollSignal() *PollSignal {
	return &PollSignal{}
}

// Wake latches one hint or releases the current wait.
func (s *PollSignal) Wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	if s.finish != nil {
		close(s.finish)
		s.finish = nil
		return
	}
	s.pending = true
}

// Wait blocks until a hint arrives, the interval elapses or ctx cancels.
func (s *PollSignal) Wait(ctx context.Context, clock Clock, interval time.Duration) {
	s.mu.Lock()
	if s.stopped || s.pending {
		s.pending = false
		s.mu.Unlock()
		return
	}
	ch := make(chan struct{})
	s.finish = ch
	s.mu.Unlock()
	select {
	case <-ch:
	case <-ctx.Done():
	case <-clockOf(clock).After(interval):
	}
	s.mu.Lock()
	if s.finish == ch {
		s.finish = nil
	}
	s.mu.Unlock()
}

// Stop resolves any current wait and ignores future wakes.
func (s *PollSignal) Stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	s.pending = false
	if s.finish != nil {
		close(s.finish)
		s.finish = nil
	}
	s.mu.Unlock()
}
