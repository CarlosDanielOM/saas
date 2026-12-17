package platform

import "context"

// loopHealthProber bounds health probes to one in-flight call per Run. A probe
// that ignores cancellation keeps the single slot until it returns, so later
// health intervals report nil instead of launching unbounded goroutines.
type loopHealthProber struct {
	inFlight chan struct{}
}

func newLoopHealthProber() *loopHealthProber {
	return &loopHealthProber{inFlight: make(chan struct{}, 1)}
}

// Probe runs one health probe bounded by HealthTimeout and ctx. It returns nil
// when the probe errors, times out, is cancelled, or a previous probe is still
// running. The probe is never allowed to block the loop, even if the job
// ignores context.
func (p *loopHealthProber) Probe(ctx context.Context, clock Clock,
	health func(context.Context) (map[string]any, error)) map[string]any {
	if p == nil || health == nil || p.inFlight == nil {
		return nil
	}
	select {
	case p.inFlight <- struct{}{}:
	default:
		return nil
	}

	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		values map[string]any
		err    error
	}
	done := make(chan result, 1)
	// Register the timeout before invoking health so a probe that blocks and
	// then has the fake clock advanced can never race the timer setup.
	timer := clock.After(HealthTimeout)
	go func() {
		defer func() { <-p.inFlight }()
		values, err := health(probeCtx)
		done <- result{values: values, err: err}
	}()
	select {
	case res := <-done:
		if res.err != nil {
			return nil
		}
		return res.values
	case <-timer:
		return nil
	case <-ctx.Done():
		return nil
	}
}
