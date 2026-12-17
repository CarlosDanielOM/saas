package domainevents

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sync"
	"time"
)

const watchdogTickInterval = 100 * time.Millisecond

// ExecutionConfig mirrors DomainEventExecutionConfig.
type ExecutionConfig struct {
	ExecutionTimeout time.Duration
	OperationTimeout time.Duration
	LeaseSafety      time.Duration
	ShutdownGrace    time.Duration
	RestartDelay     time.Duration
}

func executionConfigFrom(cfg Config) ExecutionConfig {
	return ExecutionConfig{
		ExecutionTimeout: cfg.ExecutionTimeout,
		OperationTimeout: cfg.OperationTimeout,
		LeaseSafety:      cfg.LeaseSafety,
		ShutdownGrace:    cfg.ShutdownGrace,
		RestartDelay:     cfg.RestartDelay,
	}
}

type executionConfigMillis struct {
	executionTimeoutMs int64
	operationTimeoutMs int64
	leaseSafetyMs      int64
	shutdownGraceMs    int64
	restartDelayMs     int64
}

func milliseconds(d time.Duration) int64 {
	value := d.Milliseconds()
	if value < 0 {
		return 0
	}
	return value
}

// ChildMessage is the child-to-parent IPC shape. Wake is parent-to-child.
type ChildMessage struct {
	Type  string          `json:"type"`
	Lease *ExecutionLease `json:"lease,omitempty"`
}

// ChildExit reports the observed process exit. Code is 0 on success.
type ChildExit struct {
	Code   int
	Signal string
}

// DomainEventChild is the process boundary supervised by ExecutionSupervisor.
type DomainEventChild interface {
	SendWake(callback func(error)) bool
	Kill(signal string) bool
	OnMessage(handler func(ChildMessage))
	OnError(handler func(error))
	OnExit(handler func(ChildExit))
}

// ExecutionReport carries bounded watchdog metadata; lease tokens are never
// included in reports or logs.
type ExecutionReport struct {
	EventKey       string `json:"eventKey,omitempty"`
	LeaseExpiresAt *int64 `json:"leaseExpiresAt,omitempty"`
	DurationMs     *int64 `json:"durationMs,omitempty"`
}

// Reporter receives watchdog/fork diagnostics.
type Reporter func(consumer, reason string, details ExecutionReport)

func defaultReporter(consumer, reason string, details ExecutionReport) {
	payload := map[string]any{
		"worker":   workerLogName,
		"consumer": consumer,
		"message":  reason,
	}
	if details.EventKey != "" {
		payload["eventKey"] = details.EventKey
	}
	if details.LeaseExpiresAt != nil {
		payload["leaseExpiresAt"] = *details.LeaseExpiresAt
	}
	if details.DurationMs != nil {
		payload["durationMs"] = *details.DurationMs
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintln(os.Stderr, string(encoded))
}

type supervisedSlot struct {
	child             DomainEventChild
	deadline          int64
	lease             *ExecutionLease
	executionDeadline int64
	killing           bool
	drained           bool
	done              bool
	wakeInFlight      bool
	wakePending       bool
}

type killAction struct {
	consumer string
	child    DomainEventChild
	reason   string
	details  ExecutionReport
	signal   string
	report   bool
}

type reportAction struct {
	consumer string
	reason   string
}

type wakeAction struct {
	consumer string
	child    DomainEventChild
}

// ExecutionSupervisor mirrors DomainEventExecutionSupervisor with one slot
// per consumer. A killed slot is never replaced before observed exit.
type ExecutionSupervisor struct {
	mu               sync.Mutex
	consumers        []string
	slots            map[string]*supervisedSlot
	config           executionConfigMillis
	spawn            func(string) (DomainEventChild, error)
	once             bool
	now              func() int64
	report           Reporter
	stopping         bool
	shutdownDeadline int64
	failed           bool

	drained       chan bool
	drainedClosed bool
	stopped       chan struct{}
	stoppedClosed bool
}

// NewExecutionSupervisor constructs one supervised slot per registry ID.
func NewExecutionSupervisor(consumers []string, config ExecutionConfig, spawn func(string) (DomainEventChild, error), once bool, now func() int64, report Reporter) (*ExecutionSupervisor, error) {
	seen := make(map[string]bool, len(consumers))
	for _, consumer := range consumers {
		if seen[consumer] {
			return nil, errors.New("Duplicate domain event consumer IDs")
		}
		seen[consumer] = true
	}
	if now == nil {
		now = func() int64 { return time.Now().UnixMilli() }
	}
	if report == nil {
		report = defaultReporter
	}
	if spawn == nil {
		spawn = func(string) (DomainEventChild, error) {
			return nil, errors.New("consumer spawner is not configured")
		}
	}
	supervisor := &ExecutionSupervisor{
		consumers: append([]string(nil), consumers...),
		slots:     make(map[string]*supervisedSlot, len(consumers)),
		config: executionConfigMillis{
			executionTimeoutMs: milliseconds(config.ExecutionTimeout),
			operationTimeoutMs: milliseconds(config.OperationTimeout),
			leaseSafetyMs:      milliseconds(config.LeaseSafety),
			shutdownGraceMs:    milliseconds(config.ShutdownGrace),
			restartDelayMs:     milliseconds(config.RestartDelay),
		},
		spawn:            spawn,
		once:             once,
		now:              now,
		report:           report,
		shutdownDeadline: math.MaxInt64,
		drained:          make(chan bool, 1),
		stopped:          make(chan struct{}),
	}
	for _, consumer := range consumers {
		supervisor.slots[consumer] = &supervisedSlot{
			deadline:          0,
			executionDeadline: math.MaxInt64,
		}
	}
	return supervisor, nil
}

func (s *ExecutionSupervisor) executeActions(kills []killAction, reports []reportAction, wakes []wakeAction) {
	for _, report := range reports {
		s.report(report.consumer, report.reason, ExecutionReport{})
	}
	for _, kill := range kills {
		if kill.report {
			s.report(kill.consumer, kill.reason, kill.details)
		}
		if kill.child != nil {
			func() {
				defer func() { _ = recover() }()
				kill.child.Kill(kill.signal)
			}()
		}
	}
	for _, wake := range wakes {
		s.sendWake(wake)
	}
}

// Tick checks startup/restart delays and operation, execution, lease and
// shutdown watchdogs.
func (s *ExecutionSupervisor) Tick() {
	var kills []killAction
	var reports []reportAction
	s.mu.Lock()
	now := s.now()
	for _, consumer := range s.consumers {
		slot := s.slots[consumer]
		if slot.child == nil {
			if !s.stopping && !slot.done && now >= slot.deadline {
				if action := s.startLocked(consumer, slot, now); action != nil {
					reports = append(reports, *action)
				}
			}
			continue
		}
		if slot.killing {
			continue
		}
		deadline := minDeadline(slot.deadline, slot.executionDeadline)
		if slot.lease != nil && slot.lease.LockedUntil != nil {
			deadline = minDeadline(deadline, *slot.lease.LockedUntil-s.config.leaseSafetyMs)
		}
		deadline = minDeadline(deadline, s.shutdownDeadline)
		if now >= deadline {
			if action := s.killLocked(consumer, slot, "Execution, lease, or shutdown watchdog expired", now); action != nil {
				kills = append(kills, *action)
			}
		}
	}
	s.checkDoneLocked()
	s.mu.Unlock()
	s.executeActions(kills, reports, nil)
}

func minDeadline(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func (s *ExecutionSupervisor) startLocked(consumer string, slot *supervisedSlot, now int64) *reportAction {
	slot.wakeInFlight = false
	slot.wakePending = false
	slot.killing = false
	slot.drained = false
	slot.lease = nil
	slot.executionDeadline = math.MaxInt64
	slot.deadline = now + s.config.operationTimeoutMs
	var child DomainEventChild
	var err error
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				err = fmt.Errorf("spawn panic: %v", recovered)
			}
		}()
		child, err = s.spawn(consumer)
	}()
	if err != nil || child == nil {
		slot.deadline = now + s.config.restartDelayMs
		slot.done = s.once
		s.failed = true
		s.checkDoneLocked()
		return &reportAction{consumer: consumer, reason: "Unable to fork consumer"}
	}
	slot.child = child
	child.OnMessage(func(message ChildMessage) {
		s.handleMessage(consumer, child, message)
	})
	child.OnError(func(_ error) {
		s.handleChildError(consumer, child)
	})
	child.OnExit(func(exit ChildExit) {
		s.handleExit(consumer, child, exit)
	})
	return nil
}

func (s *ExecutionSupervisor) handleMessage(consumer string, child DomainEventChild, message ChildMessage) {
	var kill *killAction
	s.mu.Lock()
	slot, exists := s.slots[consumer]
	if !exists || slot.child != child || slot.killing {
		s.mu.Unlock()
		return
	}
	now := s.now()
	boundary := minDeadline(slot.deadline, slot.executionDeadline)
	if slot.lease != nil && slot.lease.LockedUntil != nil {
		boundary = minDeadline(boundary, *slot.lease.LockedUntil-s.config.leaseSafetyMs)
	}
	if now >= boundary {
		kill = s.killLocked(consumer, slot, "Late lifecycle message after watchdog deadline", now)
		s.mu.Unlock()
		if kill != nil {
			s.executeActions([]killAction{*kill}, nil, nil)
		}
		return
	}
	invalidReason := ""
	switch message.Type {
	case "claimed":
		if slot.lease != nil || message.Lease == nil || message.Lease.LockedUntil == nil || message.Lease.LeaseToken == "" {
			invalidReason = "Invalid or overlapping execution lease"
		} else {
			lease := *message.Lease
			if lease.LockedUntil != nil {
				value := *lease.LockedUntil
				lease.LockedUntil = &value
			}
			slot.lease = &lease
			slot.executionDeadline = now + s.config.executionTimeoutMs
			slot.deadline = math.MaxInt64
		}
	case "renewed":
		if slot.lease == nil || message.Lease == nil || message.Lease.LeaseToken != slot.lease.LeaseToken || message.Lease.LockedUntil == nil {
			invalidReason = "Invalid execution lease renewal"
		} else {
			lease := *message.Lease
			if lease.LockedUntil != nil {
				value := *lease.LockedUntil
				lease.LockedUntil = &value
			}
			slot.lease = &lease
		}
	case "finished":
		slot.lease = nil
		slot.executionDeadline = math.MaxInt64
		slot.deadline = now + s.config.operationTimeoutMs
	case "drained":
		slot.drained = true
		slot.deadline = now + s.config.shutdownGraceMs
	case "polling", "draining", "beforeClaim":
		if slot.lease == nil {
			slot.deadline = now + s.config.operationTimeoutMs
		}
	}
	if invalidReason != "" {
		kill = s.killLocked(consumer, slot, invalidReason, now)
		s.mu.Unlock()
		if kill != nil {
			s.executeActions([]killAction{*kill}, nil, nil)
		}
		return
	}
	s.mu.Unlock()
	s.Tick()
}

func (s *ExecutionSupervisor) handleChildError(consumer string, child DomainEventChild) {
	var kill *killAction
	s.mu.Lock()
	slot, exists := s.slots[consumer]
	if exists && slot.child == child {
		kill = s.killLocked(consumer, slot, "Child process failed", s.now())
	}
	s.mu.Unlock()
	if kill != nil {
		s.executeActions([]killAction{*kill}, nil, nil)
	}
}

func (s *ExecutionSupervisor) handleExit(consumer string, child DomainEventChild, exit ChildExit) {
	s.mu.Lock()
	defer s.mu.Unlock()
	slot, exists := s.slots[consumer]
	if !exists || slot.child != child {
		return
	}
	slot.child = nil
	slot.done = s.once
	if s.once && (!slot.drained || exit.Code != 0 || slot.killing) {
		s.failed = true
	}
	slot.deadline = s.now() + s.config.restartDelayMs
	s.checkDoneLocked()
}

func (s *ExecutionSupervisor) killLocked(consumer string, slot *supervisedSlot, reason string, now int64) *killAction {
	if slot.killing {
		return nil
	}
	slot.killing = true
	details := ExecutionReport{}
	if slot.lease != nil {
		details.EventKey = slot.lease.EventKey
		if slot.lease.LockedUntil != nil {
			expires := *slot.lease.LockedUntil
			details.LeaseExpiresAt = &expires
		}
		if slot.executionDeadline != math.MaxInt64 {
			started := slot.executionDeadline - s.config.executionTimeoutMs
			duration := now - started
			if duration < 0 {
				duration = 0
			}
			details.DurationMs = &duration
		}
	}
	return &killAction{
		consumer: consumer,
		child:    slot.child,
		reason:   reason,
		details:  details,
		signal:   "SIGKILL",
		report:   true,
	}
}

func (s *ExecutionSupervisor) checkDoneLocked() {
	if s.once && !s.drainedClosed {
		allDone := true
		for _, consumer := range s.consumers {
			if !s.slots[consumer].done {
				allDone = false
				break
			}
		}
		if allDone {
			s.drainedClosed = true
			s.drained <- !s.failed
		}
	}
	if s.stopping && !s.stoppedClosed {
		allStopped := true
		for _, consumer := range s.consumers {
			if s.slots[consumer].child != nil {
				allStopped = false
				break
			}
		}
		if allStopped {
			s.stoppedClosed = true
			close(s.stopped)
		}
	}
}

// Wake sends one coalesced wake hint per live non-drained child.
func (s *ExecutionSupervisor) Wake() {
	var wakes []wakeAction
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return
	}
	for _, consumer := range s.consumers {
		slot := s.slots[consumer]
		if slot.child == nil || slot.killing || slot.drained {
			continue
		}
		slot.wakePending = true
		if action := s.nextWakeLocked(consumer, slot); action != nil {
			wakes = append(wakes, *action)
		}
	}
	s.mu.Unlock()
	for _, wake := range wakes {
		s.sendWake(wake)
	}
}

func (s *ExecutionSupervisor) nextWakeLocked(consumer string, slot *supervisedSlot) *wakeAction {
	child := slot.child
	if child == nil || slot.wakeInFlight || !slot.wakePending || slot.killing || slot.drained || s.stopping {
		return nil
	}
	slot.wakeInFlight = true
	slot.wakePending = false
	return &wakeAction{consumer: consumer, child: child}
}

func (s *ExecutionSupervisor) sendWake(action wakeAction) {
	child := action.child
	if child == nil {
		return
	}
	onceCallback := sync.Once{}
	callback := func(err error) {
		onceCallback.Do(func() {
			s.mu.Lock()
			var next *wakeAction
			if slot, exists := s.slots[action.consumer]; exists && slot.child == child {
				slot.wakeInFlight = false
				if err == nil {
					next = s.nextWakeLocked(action.consumer, slot)
				}
			}
			s.mu.Unlock()
			if next != nil {
				s.sendWake(*next)
			}
		})
	}
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				s.mu.Lock()
				if slot, exists := s.slots[action.consumer]; exists && slot.child == child {
					slot.wakeInFlight = false
				}
				s.mu.Unlock()
			}
		}()
		child.SendWake(callback)
	}()
}

// WaitForDrain resolves once every once-mode consumer drained and exited.
func (s *ExecutionSupervisor) WaitForDrain() <-chan bool {
	return s.drained
}

// Stop sends SIGTERM once, sets the shutdown grace deadline and returns a
// channel closed after every child exit is observed.
func (s *ExecutionSupervisor) Stop() <-chan struct{} {
	var terms []DomainEventChild
	s.mu.Lock()
	if !s.stopping {
		s.stopping = true
		now := s.now()
		s.shutdownDeadline = now + s.config.shutdownGraceMs
		for _, consumer := range s.consumers {
			slot := s.slots[consumer]
			if slot.child != nil && !slot.killing {
				terms = append(terms, slot.child)
			}
		}
	}
	s.checkDoneLocked()
	stopped := s.stopped
	s.mu.Unlock()
	for _, child := range terms {
		if child == nil {
			continue
		}
		func() {
			defer func() { _ = recover() }()
			child.Kill("SIGTERM")
		}()
	}
	return stopped
}

// KillAll marks stopping and SIGKILLs every live child.
func (s *ExecutionSupervisor) KillAll() {
	var kills []killAction
	s.mu.Lock()
	s.stopping = true
	now := s.now()
	for _, consumer := range s.consumers {
		slot := s.slots[consumer]
		if slot.child != nil && !slot.killing {
			if action := s.killLocked(consumer, slot, "Parent exiting", now); action != nil {
				kills = append(kills, *action)
			}
		}
	}
	s.checkDoneLocked()
	s.mu.Unlock()
	s.executeActions(kills, nil, nil)
}
