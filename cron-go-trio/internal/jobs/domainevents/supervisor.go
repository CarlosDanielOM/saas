package domainevents

import (
	"context"
	"errors"
	"syscall"
	"time"

	"dimacron/internal/core"
)

type slot struct {
	id        string
	wake      signal
	completed signal
	env       *core.Env
	cfg       config
}

func (s slot) run(ctx context.Context) error {
	for ctx.Err() == nil {
		p, err := spawn(s.id, s.cfg.once)
		if err == nil {
			err = s.monitor(ctx, p)
		}
		if s.cfg.once {
			return err
		}
		if ctx.Err() != nil {
			break
		}
		s.env.Log.Warn("Domain event consumer process exited", core.Fields{"consumer": s.id, "failed": err != nil})
		if s.env.Clock.Sleep(ctx, s.cfg.restart) != nil {
			break
		}
	}
	return nil
}

func (s slot) monitor(ctx context.Context, p *process) error {
	defer p.conn.Close()
	clock := s.env.Clock
	w := watchdog{cfg: s.cfg, deadline: clock.Now().Add(s.cfg.operation)}
	const check = 100 * time.Millisecond
	tick := clock.After(check)
	stop := ctx.Done()
	var failed bool
	kill := func(reason string) {
		if failed {
			return
		}
		failed = true
		_ = p.cmd.Process.Kill()
		s.env.Log.Warn(reason, w.details(s.id, clock.Now()))
	}
	var err error
	for p.messages != nil || p.exit != nil {
		select {
		case <-stop:
			stop = nil
			w.shutdown = clock.Now().Add(s.cfg.grace)
			if !failed {
				_ = p.cmd.Process.Signal(syscall.SIGTERM)
			}
		case <-s.wake:
			if !failed && !w.drained && stop != nil && p.exit != nil {
				p.wake()
			}
		case <-tick:
			if !failed && w.expired(clock.Now()) {
				core.WorkerWatchdog(s.env)
				kill("Execution, lease, or shutdown watchdog expired")
			}
			tick = clock.After(check)
		case err = <-p.exit:
			p.exit = nil
			// Bound draining even if a descriptor was inherited by a grandchild.
			_ = p.conn.SetReadDeadline(time.Now().Add(s.cfg.grace))
		case m, ok := <-p.messages:
			if !ok {
				p.messages = nil
				continue
			}
			if failed {
				continue
			}
			if !w.receive(m, clock.Now()) {
				kill("Invalid or late domain consumer lifecycle message")
				continue
			}
			if m.Type == "completed" {
				s.completed.post()
			}
			if m.Type == "draining" && !w.ready {
				w.ready = true
				s.env.Log.Info("Domain event consumer ready", core.Fields{"consumer": s.id, "pid": p.cmd.Process.Pid})
			}
		}
	}
	if err != nil {
		return err
	}
	if failed || s.cfg.once && !w.drained {
		return errors.New("domain consumer failed or exited without draining")
	}
	return nil
}

type supervisor struct {
	slots   []slot
	results chan error
	cancel  context.CancelFunc
}

// The completed signal tells the dispatcher that there are results to archive.
func supervise(ctx context.Context, env *core.Env, c config, completed signal) *supervisor {
	ctx, cancel := context.WithCancel(ctx)
	sup := &supervisor{results: make(chan error, len(definitions)), cancel: cancel}
	for _, d := range definitions {
		child := slot{id: d.ID, wake: make(signal, 1), completed: completed, env: env, cfg: c}
		sup.slots = append(sup.slots, child)
		go func() { sup.results <- child.run(ctx) }()
	}
	return sup
}
func (s *supervisor) wake() {
	for _, child := range s.slots {
		child.wake.post()
	}
}
func (s *supervisor) wait() error {
	defer s.cancel()
	var failed bool
	for range s.slots {
		if <-s.results != nil {
			failed = true
		}
	}
	if failed {
		return errors.New("one or more consumer drains failed")
	}
	return nil
}
func (s *supervisor) stop() { s.cancel(); _ = s.wait() }
