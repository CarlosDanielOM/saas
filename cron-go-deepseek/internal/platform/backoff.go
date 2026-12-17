package platform

import "time"

const (
	loopIdleInitial = time.Second
	loopIdleMax     = 5 * time.Second
	loopBurstPause  = time.Second
)

// IdleBackoff returns the shared idle polling schedule: 1 s, 2 s, 4 s, then
// 5 s. Any work resets the schedule and returns 0 so the next pass runs at once.
func IdleBackoff() func(worked bool) time.Duration {
	next := loopIdleInitial
	return func(worked bool) time.Duration {
		if worked {
			next = loopIdleInitial
			return 0
		}
		wait := next
		next *= 2
		if next > loopIdleMax {
			next = loopIdleMax
		}
		return wait
	}
}

// BurstBackoff is IdleBackoff plus a 1 s pause after every burst consecutive
// passes that did work, and after a failed pass. A nil outcome is a failed pass
// that returned an error; an outcome with Failed set is a partial failure.
func BurstBackoff(burst int) func(*Outcome) time.Duration {
	idle := IdleBackoff()
	run := 0
	return func(outcome *Outcome) time.Duration {
		if outcome == nil || outcome.Failed {
			idle = IdleBackoff()
			run = 0
			return loopBurstPause
		}
		if outcome.Events == 0 {
			run = 0
			return idle(false)
		}
		idle(true)
		run++
		if run < burst {
			return 0
		}
		run = 0
		return loopBurstPause
	}
}
