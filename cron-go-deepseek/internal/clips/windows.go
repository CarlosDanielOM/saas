package clips

import (
	"errors"
	"math"
	"sort"
)

const (
	clipCoreSeconds    = 300.0
	clipContextSeconds = 15.0
)

// AudioWindow is one padded audio scan window. Offsets are local to the
// extracted audio file; exactly one core owns each payoff.
type AudioWindow struct {
	Start            float64
	DurationSeconds  float64
	CoreStartSeconds float64
	CoreEndSeconds   float64
}

// AudioWindows ports audioWindows. It rejects non-finite or non-positive
// durations.
func AudioWindows(duration float64) ([]AudioWindow, error) {
	if !finite(duration) || duration <= 0 {
		return nil, errors.New("Invalid VOD duration")
	}
	windows := make([]AudioWindow, 0)
	for core := 0.0; core < duration; core += clipCoreSeconds {
		start := math.Max(0, core-clipContextSeconds)
		end := math.Min(duration, core+clipCoreSeconds+clipContextSeconds)
		coreEnd := math.Min(duration, core+clipCoreSeconds)
		windows = append(windows, AudioWindow{
			Start:            start,
			DurationSeconds:  end - start,
			CoreStartSeconds: core - start,
			CoreEndSeconds:   coreEnd - start,
		})
	}
	return windows, nil
}

// ShiftCandidate moves a candidate by offset seconds.
func ShiftCandidate(candidate AudioCandidate, offset float64) AudioCandidate {
	candidate.StartSeconds += offset
	candidate.PayoffSeconds += offset
	candidate.EndSeconds += offset
	return candidate
}

// DuplicateCut reports whether two cut ranges overlap by more than half the
// shorter range.
func DuplicateCut(aStart, aEnd, bStart, bEnd float64) bool {
	overlap := math.Min(aEnd, bEnd) - math.Max(aStart, bStart)
	return overlap > math.Min(aEnd-aStart, bEnd-bStart)/2
}

// Shortlist ranks candidates by confidence then start time, suppressing
// near-identical payoffs and duplicate cuts, and caps review volume.
func Shortlist(candidates []AudioCandidate, duration float64) []AudioCandidate {
	ordered := make([]AudioCandidate, len(candidates))
	copy(ordered, candidates)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Confidence != ordered[j].Confidence {
			return ordered[i].Confidence > ordered[j].Confidence
		}
		return ordered[i].StartSeconds < ordered[j].StartSeconds
	})
	selected := make([]AudioCandidate, 0)
	limit := int(math.Ceil(duration / 900))
	for _, candidate := range ordered {
		skip := false
		for _, other := range selected {
			if math.Abs(candidate.PayoffSeconds-other.PayoffSeconds) < 8 ||
				DuplicateCut(candidate.StartSeconds, candidate.EndSeconds, other.StartSeconds, other.EndSeconds) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		selected = append(selected, candidate)
		if len(selected) >= limit {
			break
		}
	}
	return selected
}

// ReviewWindowResult is the padded review range plus the candidate shifted to
// local review times.
type ReviewWindowResult struct {
	Start           float64
	DurationSeconds float64
	Candidate       AudioCandidate
}

// ReviewWindow pads a candidate by eight seconds on either side without
// losing fractional VOD times.
func ReviewWindow(candidate AudioCandidate, duration float64) ReviewWindowResult {
	start := math.Max(0, math.Floor(candidate.StartSeconds-8))
	end := math.Min(duration, math.Ceil(candidate.EndSeconds+8))
	return ReviewWindowResult{
		Start:           start,
		DurationSeconds: end - start,
		Candidate:       ShiftCandidate(candidate, -start),
	}
}
