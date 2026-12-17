package timer

import (
	"encoding/json"
	"errors"
	"math"

	"dimacron/internal/timers"
)

// Timer is one active timer decoded from the channel hash.
type Timer struct {
	ID            string
	Name          string
	FiringName    string
	Frequency     float64
	FrequencyUnit string
	Message       string
}

func (t *Timer) frequencyValue() timers.TimerFrequencyValue {
	return timers.TimerFrequencyValue{Frequency: t.Frequency, FrequencyUnit: t.FrequencyUnit}
}

// parseTimerJSON mirrors JSON.parse plus the baseline truthiness and String()
// coercions used by runTimerTick/processTimerTick. Non-object JSON values skip
// silently except null, which throws when reading active.
func parseTimerJSON(rawJSON string) (timer *Timer, skip bool, err error) {
	var raw any
	if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
		return nil, false, err
	}
	if raw == nil {
		return nil, false, errors.New("Cannot read properties of null (reading 'active')")
	}
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, true, nil
	}
	if !timers.Truthy(object["active"]) {
		return nil, true, nil
	}
	rawID, hasID := object["_id"]
	timerID := timers.StringifyValue(rawID, hasID)
	rawName, hasName := object["name"]
	name := ""
	firingName := timerID
	if hasName && timers.Truthy(rawName) {
		name = timers.StringifyValue(rawName, true)
		firingName = name
	}
	frequency := math.NaN()
	if rawFrequency, ok := object["frequency"]; ok {
		frequency = timers.ToJSNumber(rawFrequency)
	}
	frequencyUnit := ""
	if rawUnit, ok := object["frequencyUnit"].(string); ok {
		frequencyUnit = rawUnit
	}
	message := ""
	if rawMessage, ok := object["message"]; ok && timers.Truthy(rawMessage) {
		message = timers.StringifyValue(rawMessage, true)
	}
	return &Timer{
		ID:            timerID,
		Name:          name,
		FiringName:    firingName,
		Frequency:     frequency,
		FrequencyUnit: frequencyUnit,
		Message:       message,
	}, false, nil
}
