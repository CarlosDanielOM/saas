package core

import "time"

const (
	backoffFirst = time.Second
	backoffMax   = 5 * time.Second
	burstPause   = time.Second
)

// IdleBackoff paces idle polling at 1 s, 2 s, 4 s, then 5 s; a pass that did
// work resets it and asks for the next pass at once. Not safe for concurrent use.
func IdleBackoff() func(worked bool) time.Duration {
	next := backoffFirst
	return func(worked bool) time.Duration {
		if worked {
			next = backoffFirst
			return 0
		}
		wait := next
		next = min(next*2, backoffMax)
		return wait
	}
}

// BurstBackoff is IdleBackoff that also pauses 1 s after every burst
// consecutive passes with events, and after an aborted (nil) or failed pass,
// so a long backlog drains in bounded bursts. Not safe for concurrent use.
func BurstBackoff(burst int) func(*Outcome) time.Duration {
	idle, run := IdleBackoff(), 0
	return func(o *Outcome) time.Duration {
		if o == nil || o.Failed {
			idle, run = IdleBackoff(), 0
			return burstPause
		}
		if o.Events == 0 {
			run = 0
			return idle(false)
		}
		idle(true)
		if run++; run < burst {
			return 0
		}
		run = 0
		return burstPause
	}
}
