package domainevents

import (
	"time"

	"dimacron/internal/core"
	"dimacron/internal/domain"
)

type message struct {
	Type  string        `json:"type"`
	Lease *domain.Lease `json:"lease,omitempty"`
}

type watchdog struct {
	cfg                         config
	deadline, shutdown, started time.Time
	lease                       *domain.Lease
	drained, ready              bool
}

func (w *watchdog) expired(now time.Time) bool {
	return !now.Before(w.deadline) || !w.shutdown.IsZero() && !now.Before(w.shutdown) ||
		w.lease != nil && now.Add(w.cfg.safety).UnixMilli() >= w.lease.Until
}
func (w *watchdog) receive(m message, now time.Time) bool {
	if w.expired(now) || w.drained {
		return false
	}
	switch m.Type {
	case "claimed":
		if w.lease != nil || m.Lease == nil || m.Lease.Token == "" {
			return false
		}
		w.lease = m.Lease
		w.started = now
		w.deadline = now.Add(w.cfg.execution)
	case "renewed":
		if w.lease == nil || m.Lease == nil || w.lease.Token != m.Lease.Token || w.lease.EventKey != m.Lease.EventKey {
			return false
		}
		w.lease = m.Lease
	case "finished":
		w.lease = nil
		w.deadline = now.Add(w.cfg.operation)
	case "drained":
		if w.lease != nil || !w.cfg.once {
			return false
		}
		w.drained = true
		w.deadline = now.Add(w.cfg.grace)
	case "polling", "draining", "completed", "beforeClaim":
		if w.lease == nil {
			w.deadline = now.Add(w.cfg.operation)
		}
	default:
		return false
	}
	return !w.expired(now)
}
func (w *watchdog) details(id string, now time.Time) core.Fields {
	fields := core.Fields{"consumer": id}
	if w.lease != nil {
		fields["eventKey"] = w.lease.EventKey
		fields["leaseExpiresAt"] = w.lease.Until
		fields["durationMs"] = max(0, now.Sub(w.started).Milliseconds())
	}
	return fields
}
