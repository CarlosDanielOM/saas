package domainevents

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"dimacron/internal/domain"
	"dimacron/internal/platform"
)

type platformLoggerAdapter struct {
	logger platform.Logger
}

func (a platformLoggerAdapter) Log(ctx context.Context, level, worker, message string, fields map[string]any, opt LogOptions) error {
	return a.logger.Log(ctx, level, worker, message, fields, platform.LogOptions{
		Destination: opt.Destination,
		Platform:    opt.Platform,
		ChannelID:   opt.ChannelID,
	})
}

func loggerOf(env *platform.Env) Logger {
	if env == nil || env.Log == nil {
		return nil
	}
	return platformLoggerAdapter{logger: env.Log}
}

func metricsOf(env *platform.Env) Metrics {
	if env == nil || env.Metrics == nil {
		return nil
	}
	return env.Metrics
}

func consoleLog(env *platform.Env, level, worker, message string, fields map[string]any) {
	if env == nil || env.Log == nil {
		if level == "warn" || level == "error" || level == "fatal" {
			_, _ = fmt.Fprintln(os.Stderr, message)
		} else {
			_, _ = fmt.Fprintln(os.Stdout, message)
		}
		return
	}
	_ = env.Log.Log(context.Background(), level, worker, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}

// Run is the domain-events worker entry point. Without --consumer it is the
// dispatcher/parent supervisor; with --consumer it is one persistent
// supervised consumer child (validating the private IPC child environment).
func Run(ctx context.Context, env *platform.Env) error {
	if env == nil {
		return errors.New("domain events environment is required")
	}
	cfg, err := LoadConfig(env)
	if err != nil {
		return err
	}
	definition, hasConsumer, err := ParseConsumerArg(env.Args)
	if err != nil {
		return err
	}
	once := platform.HasArg(env.Args, "--once")
	dryRun := dryRunJSON(cfg, definition.Consumer, hasConsumer, once)

	if hasConsumer {
		if platform.HasArg(env.Args, "--dry-run") {
			return platform.Run(ctx, env, platform.Spec{
				Name:        workerLogName,
				Prefix:      workerPrefix,
				BatchMetric: workerBatchMetric,
				DryRun:      dryRun,
				OnFailure:   platform.Exit,
			})
		}
		ipc, err := openChildIPC(env)
		if err != nil {
			return err
		}
		return runConsumerChild(ctx, env, cfg, definition, dryRun, ipc, once)
	}
	return runParent(ctx, env, cfg, dryRun, once)
}

type parentRunner struct {
	env          *platform.Env
	cfg          Config
	once         bool
	clock        Clock
	logger       Logger
	metrics      Metrics
	store        Store
	definitions  []ConsumerDefinition
	pollSignal   *PollSignal
	wakeups      *DomainEventWakeups
	supervisor   *ExecutionSupervisor
	tickerStop   chan struct{}
	tickerClosed chan struct{}
}

func runParent(ctx context.Context, env *platform.Env, cfg Config, dryRun string, once bool) error {
	runner := &parentRunner{
		env:         env,
		cfg:         cfg,
		once:        once,
		clock:       clockOf(env.Clock),
		logger:      loggerOf(env),
		metrics:     metricsOf(env),
		definitions: DomainEventConsumers(),
		pollSignal:  NewPollSignal(),
	}
	defer runner.cleanup()
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerLogName,
		Prefix:      workerPrefix,
		BatchMetric: workerBatchMetric,
		DryRun:      dryRun,
		OnFailure:   platform.Retry,
		Setup: func(setupCtx context.Context, setupEnv *platform.Env) (*platform.Runtime, error) {
			if setupEnv.Mongo == nil {
				return nil, errors.New("Mongo client is not configured")
			}
			db, err := setupEnv.Mongo.Database(setupCtx, "DomainEventsWorker:dispatcher")
			if err != nil {
				return nil, err
			}
			runner.store = NewMongoStore(db, runner.clock)
			if runner.store == nil {
				return nil, errors.New("Mongo database is required")
			}
			if err := runner.store.InitDeliveryIndex(setupCtx); err != nil {
				return nil, err
			}
			if !runner.once {
				if err := runner.startSupervisor(); err != nil {
					return nil, err
				}
				if runner.cfg.WakeupsEnabled {
					runner.wakeups = NewWakeups(WakeupOptions{
						OnWake:       func() { runner.pollSignal.Wake() },
						CreateClient: func() (WakeupClient, error) { return NewRedisWakeupClient(setupEnv, defaultWakeupTimeout) },
						Timeout:      defaultWakeupTimeout,
						Retry:        defaultWakeupRetry,
						Idle:         defaultWakeupIdle,
						Enabled:      func() bool { return runner.cfg.WakeupsEnabled },
					})
					runner.wakeups.Start()
				}
			}
			return &platform.Runtime{
				Pass: func(passCtx context.Context) (platform.Outcome, error) {
					return runner.pass(passCtx)
				},
				Delay: func(platform.Outcome, error) time.Duration { return 0 },
			}, nil
		},
	})
}

func (r *parentRunner) startSupervisor() error {
	if r.supervisor != nil {
		return nil
	}
	ids := make([]string, 0, len(r.definitions))
	for _, definition := range r.definitions {
		ids = append(ids, definition.Consumer)
	}
	supervisor, err := NewExecutionSupervisor(ids, executionConfigFrom(r.cfg), func(consumer string) (DomainEventChild, error) {
		return spawnChildProcess(r.env, r.cfg, r.once, consumer)
	}, r.once, nil, nil)
	if err != nil {
		return err
	}
	r.supervisor = supervisor
	r.tickerStop = make(chan struct{})
	r.tickerClosed = make(chan struct{})
	supervisor.Tick()
	go func() {
		defer close(r.tickerClosed)
		for {
			select {
			case <-r.tickerStop:
				return
			case <-r.clock.After(watchdogTickInterval):
				supervisor.Tick()
			}
		}
	}()
	return nil
}

func (r *parentRunner) pass(ctx context.Context) (platform.Outcome, error) {
	if r.once {
		return r.passOnce(ctx)
	}
	processed := 0
	for {
		dispatched, err := DispatchDomainEvents(context.WithoutCancel(ctx), r.store, r.clock, r.definitions, r.cfg.BatchSize)
		if err != nil {
			consoleLog(r.env, platform.LogLevelWarn, workerLogName, "Domain event dispatch failed", map[string]any{"error": err.Error()})
			if ctx.Err() != nil {
				return platform.Outcome{Events: processed}, nil
			}
			r.pollSignal.Wait(ctx, r.clock, r.cfg.PollInterval)
			if ctx.Err() != nil {
				return platform.Outcome{Events: processed}, nil
			}
			continue
		}
		processed += dispatched
		if dispatched > 0 && r.cfg.WakeupsEnabled && r.supervisor != nil {
			r.supervisor.Wake()
		}
		if ctx.Err() != nil {
			return platform.Outcome{Events: processed}, nil
		}
		if int64(dispatched) < r.cfg.BatchSize {
			r.pollSignal.Wait(ctx, r.clock, r.cfg.PollInterval)
		}
		if ctx.Err() != nil {
			return platform.Outcome{Events: processed}, nil
		}
	}
}

func (r *parentRunner) passOnce(ctx context.Context) (platform.Outcome, error) {
	// Let an in-flight dispatch batch finish after SIGTERM; polling waits still
	// stop immediately on context cancellation.
	dispatched, err := DispatchDomainEvents(context.WithoutCancel(ctx), r.store, r.clock, r.definitions, r.cfg.BatchSize)
	if err != nil {
		return platform.Outcome{}, err
	}
	if ctx.Err() != nil {
		return platform.Outcome{}, ctx.Err()
	}
	if r.supervisor == nil {
		if err := r.startSupervisor(); err != nil {
			return platform.Outcome{}, err
		}
	}
	select {
	case success := <-r.supervisor.WaitForDrain():
		if !success {
			return platform.Outcome{}, errors.New("One or more consumer drains failed")
		}
		return platform.Outcome{Events: dispatched}, nil
	case <-ctx.Done():
		return platform.Outcome{}, ctx.Err()
	}
}
func (r *parentRunner) cleanup() {
	if r.pollSignal != nil {
		r.pollSignal.Stop()
	}
	if r.wakeups != nil {
		r.wakeups.Stop()
		r.wakeups = nil
	}
	if r.supervisor == nil {
		return
	}
	stopped := r.supervisor.Stop()
	grace := r.cfg.ShutdownGrace + r.cfg.RestartDelay + 2*time.Second
	if grace < 5*time.Second {
		grace = 5 * time.Second
	}
	timer := time.NewTimer(grace)
	select {
	case <-stopped:
		timer.Stop()
	case <-timer.C:
		r.supervisor.KillAll()
		extra := time.NewTimer(2 * time.Second)
		select {
		case <-stopped:
			extra.Stop()
		case <-extra.C:
		}
	}
	if r.tickerStop != nil {
		close(r.tickerStop)
		r.tickerStop = nil
	}
	if r.tickerClosed != nil {
		<-r.tickerClosed
		r.tickerClosed = nil
	}
}

func runConsumerChild(ctx context.Context, env *platform.Env, cfg Config, definition ConsumerDefinition, dryRun string, ipc *childIPC, once bool) error {
	defer ipc.Close()
	pollSignal := NewPollSignal()
	exit := func(code int) {
		os.Exit(code)
	}
	ipc.StartReading(pollSignal, func() { exit(1) })

	send := func(message ChildMessage) error {
		if err := ipc.Send(message); err != nil {
			exit(1)
			return err
		}
		return nil
	}
	sendOrExit := func(message ChildMessage) {
		if err := send(message); err != nil {
			exit(1)
		}
	}
	runtime := &ConsumerRuntime{
		ShouldStop:  func() bool { return ctx.Err() != nil },
		BeforeClaim: func(string) { sendOrExit(ChildMessage{Type: "beforeClaim"}) },
		Claimed: func(lease ExecutionLease) {
			sendOrExit(ChildMessage{Type: "claimed", Lease: cloneLease(lease)})
		},
		Renewed: func(lease ExecutionLease) {
			sendOrExit(ChildMessage{Type: "renewed", Lease: cloneLease(lease)})
		},
		LeaseLost: func(lost error) {
			_, _ = fmt.Fprintf(os.Stderr, "Domain event lease lost (%s): %v\n", definition.Consumer, lost)
			exit(1)
		},
		Finished: func() { sendOrExit(ChildMessage{Type: "finished"}) },
	}

	var drainer *Drainer
	var handler domain.Handler
	err := platform.Run(ctx, env, platform.Spec{
		Name:        workerLogName,
		Prefix:      workerPrefix,
		BatchMetric: workerBatchMetric,
		DryRun:      dryRun,
		OnFailure:   platform.Retry,
		Setup: func(setupCtx context.Context, setupEnv *platform.Env) (*platform.Runtime, error) {
			if setupEnv.Mongo == nil {
				return nil, errors.New("Mongo client is not configured")
			}
			db, err := setupEnv.Mongo.Database(setupCtx, "DomainEventsWorker:"+definition.Consumer)
			if err != nil {
				return nil, err
			}
			store := NewMongoStore(db, clockOf(setupEnv.Clock))
			if store == nil {
				return nil, errors.New("Mongo database is required")
			}
			if err := store.InitDeliveryIndex(setupCtx); err != nil {
				return nil, err
			}
			handlers := buildHandlers(setupEnv)
			handler = handlers[definition.Consumer]
			if handler == nil {
				return nil, fmt.Errorf("domain event consumer %s handler is not configured", definition.Consumer)
			}
			drainer = &Drainer{Store: store, Clock: clockOf(setupEnv.Clock), Logger: loggerOf(setupEnv), Metrics: metricsOf(setupEnv)}
			return &platform.Runtime{
				Pass: func(passCtx context.Context) (platform.Outcome, error) {
					return runChildPass(passCtx, env, cfg, definition, drainer, handler, runtime, once, pollSignal, send, exit)
				},
				Delay: func(platform.Outcome, error) time.Duration { return 0 },
			}, nil
		},
	})
	if definition.Consumer == "stream-analytics-v1" {
		closeStreamAnalyticsDeps(env, handler, cfg.ShutdownGrace)
	}
	return err
}

type contextCloser interface {
	Close(context.Context) error
}

func closeStreamAnalyticsDeps(env *platform.Env, handler domain.Handler, grace time.Duration) {
	timeout := grace
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	closed := false
	if closer, ok := handler.(contextCloser); ok {
		_ = closer.Close(closeCtx)
		closed = true
	}
	if env != nil {
		if closer, ok := env.Growth.(contextCloser); ok {
			if !closed {
				_ = closer.Close(closeCtx)
			}
		}
	}
}

func cloneLease(lease ExecutionLease) *ExecutionLease {
	copied := lease
	if lease.LockedUntil != nil {
		value := *lease.LockedUntil
		copied.LockedUntil = &value
	}
	return &copied
}

func runChildPass(
	ctx context.Context,
	env *platform.Env,
	cfg Config,
	definition ConsumerDefinition,
	drainer *Drainer,
	handler domain.Handler,
	runtime *ConsumerRuntime,
	once bool,
	pollSignal *PollSignal,
	send func(ChildMessage) error,
	exit func(int),
) (platform.Outcome, error) {
	processed := 0
	clock := clockOf(env.Clock)
	for {
		if ctx.Err() != nil {
			return platform.Outcome{Events: processed}, nil
		}
		if err := send(ChildMessage{Type: "draining"}); err != nil {
			exit(1)
			return platform.Outcome{}, err
		}
		workCtx := context.WithoutCancel(ctx)
		result, err := drainer.Drain(workCtx, DrainOptions{
			Definition:  definition,
			Handler:     handler,
			BatchSize:   cfg.BatchSize,
			MaxAttempts: cfg.MaxAttempts,
			LeaseMs:     cfg.LeaseMs,
			Runtime:     runtime,
		})
		if err != nil {
			consoleLog(env, platform.LogLevelWarn, definition.Consumer, "Domain event consumer failed", map[string]any{
				"error":    err.Error(),
				"consumer": definition.Consumer,
			})
			if once {
				return platform.Outcome{Events: processed}, err
			}
			if ctx.Err() != nil {
				return platform.Outcome{Events: processed}, nil
			}
			if err := send(ChildMessage{Type: "polling"}); err != nil {
				exit(1)
				return platform.Outcome{}, err
			}
			pollSignal.Wait(ctx, clock, cfg.PollInterval)
			if ctx.Err() != nil {
				return platform.Outcome{Events: processed}, nil
			}
			continue
		}
		processed += result.Succeeded + result.Skipped + result.Dead + result.Retried +
			result.AlreadyComplete + result.Deferred
		if ctx.Err() != nil {
			return platform.Outcome{Events: processed}, nil
		}
		if int64(result.Ready) >= cfg.BatchSize || int64(result.Scanned) >= cfg.BatchSize {
			continue
		}
		if once {
			if err := send(ChildMessage{Type: "drained"}); err != nil {
				exit(1)
				return platform.Outcome{}, err
			}
			return platform.Outcome{Events: processed}, nil
		}
		if err := send(ChildMessage{Type: "polling"}); err != nil {
			exit(1)
			return platform.Outcome{}, err
		}
		pollSignal.Wait(ctx, clock, cfg.PollInterval)
		if ctx.Err() != nil {
			return platform.Outcome{Events: processed}, nil
		}
	}
}
