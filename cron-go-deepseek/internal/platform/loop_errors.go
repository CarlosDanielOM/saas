package platform

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"
)

// Sentinel errors returned by Run. Concrete failures wrap the underlying
// cause as well, so errors.Is and errors.As find both the loop error and the
// job's original error.
var (
	ErrStartupFailed   = errors.New("startup failed")
	ErrPassFailed      = errors.New("pass failed")
	ErrWatchdogTimeout = errors.New("watchdog timeout")
	ErrOnceInterrupted = errors.New("once interrupted")
)

// StartupError reports that Setup failed before the loop began.
type StartupError struct {
	Err error
}

func (e *StartupError) Error() string {
	if e == nil || e.Err == nil {
		return ErrStartupFailed.Error()
	}
	return ErrStartupFailed.Error() + ": " + e.Err.Error()
}

func (e *StartupError) Unwrap() []error {
	if e == nil || e.Err == nil {
		return []error{ErrStartupFailed}
	}
	return []error{ErrStartupFailed, e.Err}
}

// PassError reports that a pass failed and stopped the worker (onFailure exit),
// or that a --once pass reported Failed without a Go error.
type PassError struct {
	Err error
}

func (e *PassError) Error() string {
	if e == nil || e.Err == nil {
		return ErrPassFailed.Error()
	}
	return ErrPassFailed.Error() + ": " + e.Err.Error()
}

func (e *PassError) Unwrap() []error {
	if e == nil || e.Err == nil {
		return []error{ErrPassFailed}
	}
	return []error{ErrPassFailed, e.Err}
}

// WatchdogError reports that Setup or a pass exceeded the configured watchdog.
// The loop cancelled that work and returned without waiting for it to unblock.
type WatchdogError struct {
	Phase   string
	Timeout time.Duration
}

func (e *WatchdogError) Error() string {
	phase := "work"
	if e != nil && e.Phase != "" {
		phase = e.Phase
	}
	timeout := time.Duration(0)
	if e != nil {
		timeout = e.Timeout
	}
	return fmt.Sprintf("%s exceeded the %s-second watchdog", phase, loopSeconds(timeout))
}

func (e *WatchdogError) Unwrap() error { return ErrWatchdogTimeout }

// OnceError reports a --once invocation that was interrupted or canceled before
// completing a successful pass.
type OnceError struct {
	Cause  error
	Reason string
}

func (e *OnceError) Error() string {
	message := "once run interrupted before a successful pass"
	if e != nil && e.Reason != "" {
		message = e.Reason
	}
	if e != nil && e.Cause != nil {
		message += ": " + e.Cause.Error()
	}
	return message
}

func (e *OnceError) Unwrap() []error {
	errs := []error{ErrOnceInterrupted}
	if e != nil && e.Cause != nil {
		errs = append(errs, e.Cause)
	}
	return errs
}

// PhasedError attaches completed phase timings to a pass error so Run reports
// them in the failed batch metrics.
type PhasedError struct {
	Err    error
	Phases map[string]float64
}

func (e *PhasedError) Error() string {
	if e == nil || e.Err == nil {
		return ErrPassFailed.Error()
	}
	return e.Err.Error()
}

func (e *PhasedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// loopPassCause unwraps a *PhasedError after its phases have been reported so
// PassError wraps the job's underlying cause, while errors.Is and errors.As
// still match it.
func loopPassCause(err error) error {
	if phased, ok := err.(*PhasedError); ok && phased != nil && phased.Err != nil {
		return phased.Err
	}
	return err
}

// loopErrorPhases extracts phase timings carried by a pass error. Besides
// PhasedError it accepts the baseline error shape (a Phases() method, a
// PhaseDurations() method, or an exported Phases map field).
func loopErrorPhases(err error) map[string]float64 {
	if err == nil {
		return nil
	}
	var phased *PhasedError
	if errors.As(err, &phased) && phased != nil {
		return phased.Phases
	}
	var byPhases interface {
		Phases() map[string]float64
	}
	if errors.As(err, &byPhases) && byPhases != nil {
		if phases := byPhases.Phases(); phases != nil {
			return phases
		}
	}
	var byDurations interface {
		PhaseDurations() map[string]float64
	}
	if errors.As(err, &byDurations) && byDurations != nil {
		if phases := byDurations.PhaseDurations(); phases != nil {
			return phases
		}
	}
	return loopFieldPhases(err)
}

func loopFieldPhases(err error) (phases map[string]float64) {
	defer func() {
		if recover() != nil {
			phases = nil
		}
	}()
	value := reflect.ValueOf(err)
	if !value.IsValid() {
		return nil
	}
	if value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return nil
		}
		value = value.Elem()
	}
	if value.Kind() != reflect.Struct {
		return nil
	}
	for _, name := range []string{"Phases", "PhaseDurations"} {
		field := value.FieldByName(name)
		if !field.IsValid() || !field.CanInterface() {
			continue
		}
		if phases, ok := field.Interface().(map[string]float64); ok {
			return phases
		}
	}
	return nil
}

// loopIsCancellation distinguishes a pass/setup that stopped because the Run
// context was canceled from a genuine job error.
func loopIsCancellation(ctx context.Context, err error) bool {
	if ctx == nil || err == nil || ctx.Err() == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return errors.Is(err, ctx.Err())
}
