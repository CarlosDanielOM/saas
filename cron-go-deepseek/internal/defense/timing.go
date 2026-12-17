package defense

import "time"

// TimedPhase records the wall-clock duration of one baseline phase, including
// failed phases, mirroring performance.now() around the TypeScript work.
func TimedPhase[T any](phases map[string]float64, name string, work func() (T, error)) (T, error) {
	started := time.Now()
	value, err := work()
	if phases != nil {
		phases[name] = float64(time.Since(started)) / float64(time.Millisecond)
	}
	return value, err
}

// TimedPhase3 is TimedPhase for work returning a two-value success flag.
func TimedPhase3[T any](phases map[string]float64, name string, work func() (T, bool, error)) (T, bool, error) {
	started := time.Now()
	value, ok, err := work()
	if phases != nil {
		phases[name] = float64(time.Since(started)) / float64(time.Millisecond)
	}
	return value, ok, err
}
