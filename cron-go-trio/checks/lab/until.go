package lab

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

var (
	errConsumerScope = errors.New("normal mode is restricted to stream-memory, follow-ledger and domain-events")
	errEarlyExit     = errors.New("consumer exited before requested shutdown")
)

// RunUntil exercises scheduling and delivery during normal polling.
// ready must use its context for all store calls. This never satisfies the
// separate --once requirement and accepts no worker or argument overrides.
func (s *Suite) RunUntil(ctx context.Context, vars map[string]string, ready func(context.Context) (bool, error)) error {
	s.note("binary consumer")
	if s.Name != "stream-memory" && s.Name != "follow-ledger" && s.Name != "domain-events" {
		return errConsumerScope
	}
	if ready == nil {
		return errors.New("missing worker condition")
	}
	env, err := s.binaryEnv(vars)
	if err != nil {
		return err
	}
	budget := 3 * time.Second
	if s.Name == "domain-events" {
		budget = 10 * time.Second
	}
	probe, stop := context.WithTimeout(ctx, budget)
	defer stop()
	cmd := workerCommand(probe, "/app/cron", []string{"--worker=" + s.Name}, env)
	// Allow one full one-second Redis blocking read before escalation.
	cmd.WaitDelay = 2 * time.Second
	if s.Name == "domain-events" {
		cmd.WaitDelay = 12 * time.Second
	}
	return runCommand(ctx, cmd, func() error { return waitUntil(probe, stop, cmd, ready) })
}

func waitUntil(ctx context.Context, stop context.CancelFunc, cmd *exec.Cmd, ready func(context.Context) (bool, error)) (err error) {
	done := make(chan struct{})
	var exit error
	go func() {
		exit = cmd.Wait()
		close(done)
	}()
	defer func() {
		stop() // CommandContext sends SIGTERM, then SIGKILL after WaitDelay.
		<-done
		// With our Cancel hook, a successfully signaled child exiting 0
		// yields context.Canceled. A spontaneous clean exit yields nil.
		if err != nil || errors.Is(exit, context.Canceled) {
			return
		}
		err = exit
		if err == nil {
			err = errEarlyExit
		}
	}()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.Join(errEarlyExit, exit)
		case <-ticker.C:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			ok, err := ready(ctx)
			if err != nil {
				return err
			}
			if ok {
				return ctx.Err()
			}
		}
	}
}

// ConsumerCheckpoint records the current assertion's source location for
// multi-step consumer checks without exposing the fixture data.
func (s *Suite) ConsumerCheckpoint() { s.note("binary consumer") }
