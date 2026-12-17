// Package supervisor runs the cron workers as self-restarting child processes.
package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"dimacron/internal/platform"
	"dimacron/internal/registry"
)

type dependencies struct {
	spawner    spawner
	signalCh   <-chan os.Signal
	parentEnv  func() []string
	executable string
}

type restartEntry struct {
	cancel chan struct{}
}

type childHandle struct {
	process childProcess
	done    chan struct{}
	exited  bool
}

type managedWorker struct {
	def          registry.Worker
	process      *childHandle
	restartCount int
	exitCode     int
}

type supervisor struct {
	cfg   config
	env   *platform.Env
	ctx   context.Context
	deps  dependencies
	clock platform.Clock

	workers []*managedWorker

	mu              sync.Mutex
	started         bool
	stopping        bool
	shutdownStarted bool
	shutdownDone    chan struct{}
	children        map[*childHandle]struct{}
	restarts        map[*managedWorker]*restartEntry
}

// Run starts and supervises every registered cron worker until shutdown.
func Run(ctx context.Context, env *platform.Env) error {
	if ctx == nil {
		ctx = context.Background()
	}
	executable, err := os.Executable()
	if err != nil {
		logBootstrapFailure(ctx, env)
		return fmt.Errorf("cron supervisor: resolve executable: %w", err)
	}
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	deps := dependencies{
		spawner:    execSpawner{},
		signalCh:   signals,
		parentEnv:  os.Environ,
		executable: executable,
	}
	return run(ctx, env, deps, registry.All)
}

func logBootstrapFailure(ctx context.Context, env *platform.Env) {
	if env == nil || env.Log == nil {
		return
	}
	_ = env.Log.Log(ctx, "error", "cron_supervisor", "Failed to bootstrap cron supervisor", map[string]any{}, platform.LogOptions{Destination: "console"})
}

func clockFor(env *platform.Env) platform.Clock {
	if env != nil && env.Clock != nil {
		return env.Clock
	}
	return platform.RealClock{}
}

func run(ctx context.Context, env *platform.Env, deps dependencies, defs []registry.Worker) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if env == nil {
		return errors.New("cron supervisor: nil env")
	}
	cfg := resolveConfig(env.Vars, env.Args)
	if deps.parentEnv == nil {
		deps.parentEnv = os.Environ
	}
	s := &supervisor{
		cfg:      cfg,
		env:      env,
		ctx:      ctx,
		deps:     deps,
		clock:    clockFor(env),
		children: make(map[*childHandle]struct{}),
		restarts: make(map[*managedWorker]*restartEntry),
	}
	for _, def := range defs {
		s.workers = append(s.workers, &managedWorker{def: def})
	}

	enabledNames := make([]string, 0, len(s.workers))
	for _, managed := range s.workers {
		if s.enabled(managed.def) {
			enabledNames = append(enabledNames, managed.def.Name)
		}
	}
	mode := "normal"
	if cfg.once {
		mode = "once"
	}
	s.logInfo("Starting cron supervisor", map[string]any{
		"runtime":        "go",
		"restartDelayMs": cfg.restartDelayMs,
		"workers":        enabledNames,
		"mode":           mode,
		"dryRun":         cfg.dryRun,
	})
	s.start()
	if cfg.once || cfg.dryRun {
		return s.waitForExit(ctx)
	}
	return s.waitForShutdown(ctx)
}

func (s *supervisor) enabled(worker registry.Worker) bool {
	if worker.EnabledEnv == "" {
		return true
	}
	if s.env == nil || s.env.Vars == nil {
		return true
	}
	value, ok := s.env.Vars.Lookup(worker.EnabledEnv)
	if !ok {
		return true
	}
	return value != "false"
}

func (s *supervisor) start() {
	s.mu.Lock()
	if s.started || s.stopping {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	for _, managed := range s.workers {
		if s.enabled(managed.def) {
			s.startWorker(managed)
		} else {
			s.logInfo("Cron worker disabled; not starting", map[string]any{
				"name":       managed.def.Name,
				"enabledEnv": managed.def.EnabledEnv,
			})
		}
	}
}

func (s *supervisor) startWorker(managed *managedWorker) {
	s.mu.Lock()
	if s.stopping || managed.process != nil {
		s.mu.Unlock()
		return
	}
	launch := resolveWorkerLaunch(managed.def, s.cfg, s.deps.executable, s.deps.parentEnv())
	process, err := s.deps.spawner.Spawn(launch)
	if err != nil {
		managed.exitCode = 1
		s.mu.Unlock()
		s.logWorkerError(managed, "spawn", err)
		s.scheduleRestart(managed)
		return
	}
	handle := &childHandle{
		process: process,
		done:    make(chan struct{}),
	}
	managed.process = handle
	s.children[handle] = struct{}{}
	pid := process.PID()
	restartCount := managed.restartCount
	s.mu.Unlock()
	s.logInfo("Started cron worker process", map[string]any{
		"name":         managed.def.Name,
		"pid":          pid,
		"runtime":      "go",
		"restartCount": restartCount,
	})
	go s.waitChild(managed, handle)
}

func (s *supervisor) waitChild(managed *managedWorker, handle *childHandle) {
	code, sig, err := handle.process.Wait()
	s.mu.Lock()
	if managed.process != handle {
		handle.exited = true
		if _, ok := s.children[handle]; ok {
			delete(s.children, handle)
		}
		close(handle.done)
		s.mu.Unlock()
		return
	}
	handle.exited = true
	managed.process = nil
	failed := err != nil
	if failed {
		managed.exitCode = 1
	} else {
		managed.exitCode = code
	}
	exitCode := managed.exitCode
	stopping := s.stopping
	restarting := !stopping && !s.cfg.once && !s.cfg.dryRun
	s.mu.Unlock()

	if failed {
		s.logWorkerError(managed, "process", err)
	}
	var signalField any
	if sig != "" {
		signalField = sig
	}
	s.logWarn("Cron worker process exited", map[string]any{
		"name":       managed.def.Name,
		"code":       exitCode,
		"signal":     signalField,
		"restarting": restarting,
	})
	s.scheduleRestart(managed)

	s.mu.Lock()
	if _, ok := s.children[handle]; ok {
		delete(s.children, handle)
	}
	close(handle.done)
	s.mu.Unlock()
}

func (s *supervisor) scheduleRestart(managed *managedWorker) {
	s.mu.Lock()
	if s.stopping || s.cfg.once || s.cfg.dryRun {
		s.mu.Unlock()
		return
	}
	if _, exists := s.restarts[managed]; exists {
		s.mu.Unlock()
		return
	}
	if managed.process != nil {
		s.mu.Unlock()
		return
	}
	managed.restartCount++
	entry := &restartEntry{cancel: make(chan struct{})}
	s.restarts[managed] = entry
	timerCh := s.clock.After(s.cfg.restartDelay)
	s.mu.Unlock()

	if s.env != nil && s.env.Metrics != nil {
		s.env.Metrics.Observe("worker", managed.def.Prefix+".restarts", 1, "error", "")
	}

	go func() {
		select {
		case <-timerCh:
			s.mu.Lock()
			current, ok := s.restarts[managed]
			if !ok || current != entry {
				s.mu.Unlock()
				return
			}
			delete(s.restarts, managed)
			stopped := s.stopping
			s.mu.Unlock()
			if stopped {
				return
			}
			s.startWorker(managed)
		case <-entry.cancel:
			return
		}
	}()
}

func (s *supervisor) waitForExit(ctx context.Context) error {
	s.mu.Lock()
	handles := make([]*childHandle, 0, len(s.children))
	for handle := range s.children {
		handles = append(handles, handle)
	}
	s.mu.Unlock()

	allDone := make(chan struct{})
	if len(handles) == 0 {
		close(allDone)
	} else {
		go func() {
			for _, handle := range handles {
				<-handle.done
			}
			close(allDone)
		}()
	}

	select {
	case <-allDone:
		s.mu.Lock()
		interrupted := s.stopping
		s.mu.Unlock()
		if interrupted {
			return errors.New("cron supervisor: interrupted")
		}
		if s.failed() {
			mode := "once"
			if s.cfg.dryRun {
				mode = "dry-run"
			}
			return fmt.Errorf("cron supervisor: %s run failed", mode)
		}
		return nil
	case sig, ok := <-s.deps.signalCh:
		name := "SIGTERM"
		if ok && sig != nil {
			name = signalName(sig)
		}
		s.shutdown(name)
		return fmt.Errorf("cron supervisor: interrupted by %s", name)
	case <-ctx.Done():
		s.shutdown("SIGTERM")
		return fmt.Errorf("cron supervisor: interrupted: %w", ctx.Err())
	}
}

func (s *supervisor) waitForShutdown(ctx context.Context) error {
	select {
	case sig, ok := <-s.deps.signalCh:
		name := "SIGTERM"
		if ok && sig != nil {
			name = signalName(sig)
		}
		s.shutdown(name)
		return nil
	case <-ctx.Done():
		s.shutdown("SIGTERM")
		return nil
	}
}

func (s *supervisor) failed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, managed := range s.workers {
		if managed.exitCode != 0 {
			return true
		}
	}
	return false
}

func (s *supervisor) shutdown(signal string) {
	s.mu.Lock()
	if s.shutdownStarted {
		done := s.shutdownDone
		s.mu.Unlock()
		<-done
		return
	}
	s.shutdownStarted = true
	s.shutdownDone = make(chan struct{})
	s.stopping = true
	for _, entry := range s.restarts {
		close(entry.cancel)
	}
	clear(s.restarts)
	children := make([]*childHandle, 0, len(s.children))
	for handle := range s.children {
		children = append(children, handle)
	}
	workerInfos := make([]map[string]any, 0, len(s.workers))
	for _, managed := range s.workers {
		var pid any
		if managed.process != nil {
			pid = managed.process.process.PID()
		}
		workerInfos = append(workerInfos, map[string]any{
			"name": managed.def.Name,
			"pid":  pid,
		})
	}
	s.mu.Unlock()

	s.logInfo("Shutting down cron supervisor", map[string]any{
		"signal":  signal,
		"workers": workerInfos,
	})
	s.signalChildren(children, syscall.SIGTERM)
	if len(children) > 0 {
		doneCh := make(chan struct{})
		go func() {
			for _, handle := range children {
				<-handle.done
			}
			close(doneCh)
		}()
		select {
		case <-doneCh:
		case <-s.clock.After(shutdownTimeout):
		}
	}
	s.signalChildren(children, syscall.SIGKILL)

	s.mu.Lock()
	close(s.shutdownDone)
	s.mu.Unlock()
}

func (s *supervisor) signalChildren(children []*childHandle, sig syscall.Signal) {
	s.mu.Lock()
	targets := make([]childProcess, 0, len(children))
	for _, handle := range children {
		if handle.exited {
			continue
		}
		if _, ok := s.children[handle]; !ok {
			continue
		}
		targets = append(targets, handle.process)
	}
	s.mu.Unlock()
	for _, process := range targets {
		_ = process.Signal(sig)
	}
}

func (s *supervisor) logInfo(message string, fields map[string]any) {
	s.log("info", message, fields)
}

func (s *supervisor) logWarn(message string, fields map[string]any) {
	s.log("warn", message, fields)
}

func (s *supervisor) logError(message string, fields map[string]any) {
	s.log("error", message, fields)
}

func (s *supervisor) log(level, message string, fields map[string]any) {
	if s.env == nil || s.env.Log == nil {
		return
	}
	_ = s.env.Log.Log(s.ctx, level, "cron_supervisor", message, fields, platform.LogOptions{Destination: "console"})
}

func (s *supervisor) logWorkerError(managed *managedWorker, step string, err error) {
	code := workerErrorCode(err)
	if s.env != nil && s.env.Metrics != nil {
		s.env.Metrics.Observe("worker", managed.def.Prefix+".errors", 1, "error", "")
	}
	s.logError("Cron worker process failed", map[string]any{
		"name": managed.def.Name,
		"step": step,
		"code": code,
	})
}
