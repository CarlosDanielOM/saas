package mediaoptimize

import (
	"context"
	"errors"
	"sync"

	"dimacron/internal/media"
)

var (
	errLost      = errors.New("lost media lease")
	errPressure  = errors.New("host pressure")
	errUncertain = errors.New("could not confirm media publication")
)

// Cancel expensive operations on shutdown, sustained pressure or lease loss.
// Cleanup and final fenced writes use the pass context, which outlives this
// child. Wait for monitors so no later pass can inherit a heartbeat.
func (w *worker) monitor(parent context.Context, a *asset) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	stop := context.AfterFunc(w.stopping, func() { cancel(context.Canceled) })
	if w.stopping.Err() != nil {
		cancel(context.Canceled)
	}
	var group sync.WaitGroup
	group.Go(func() {
		tick := w.env.Clock.After(heartbeatInterval)
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick:
				tick = w.env.Clock.After(heartbeatInterval)
				owned, err := w.store.heartbeat(ctx, a, w.env.Clock.Now())
				if ctx.Err() != nil {
					return
				}
				if err != nil {
					w.env.Log.Warn("media-optimize: Heartbeat failed", nil)
				}
				if err != nil || !owned {
					cancel(errLost)
					return
				}
			}
		}
	})
	group.Go(func() {
		pressure := media.NewPressureTracker(media.SustainedPressureDuration)
		tick := w.env.Clock.After(media.PressureInterval)
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick:
				tick = w.env.Clock.After(media.PressureInterval)
				p, err := w.tools.ReadHostPressure()
				if err != nil {
					w.env.Log.Warn("media-optimize: Host pressure check failed", nil)
				}
				if err != nil || pressure.Record(w.env.Clock.Now(), p) {
					cancel(errPressure)
					return
				}
			}
		}
	})
	return ctx, func() { stop(); cancel(nil); group.Wait() }
}

func (w *worker) interrupted(ctx context.Context) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	// AfterFunc runs asynchronously. Check the original signal at publication
	// boundaries too, including a stop received during the final upload.
	if w.stopping.Err() != nil {
		return context.Canceled
	}
	return nil
}
