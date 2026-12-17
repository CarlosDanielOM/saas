package mediaoptimize

import (
	"sync"
	"time"
)

// Ticker is the stoppable interval timer returned by Scheduler.Every.
type Ticker interface {
	Stop()
}

// Scheduler starts bounded periodic callbacks for one in-flight job. Tests
// inject a deterministic fake so no real timers or sleeps are needed.
type Scheduler interface {
	Every(interval time.Duration, fn func()) Ticker
}

type realScheduler struct{}

type realTicker struct {
	stop chan struct{}
	once sync.Once
}

func (t *realTicker) Stop() {
	t.once.Do(func() { close(t.stop) })
}

func (realScheduler) Every(interval time.Duration, fn func()) Ticker {
	ticker := &realTicker{stop: make(chan struct{})}
	go func() {
		timer := time.NewTicker(interval)
		defer timer.Stop()
		for {
			select {
			case <-ticker.stop:
				return
			case <-timer.C:
				select {
				case <-ticker.stop:
					return
				default:
				}
				fn()
			}
		}
	}()
	return ticker
}
