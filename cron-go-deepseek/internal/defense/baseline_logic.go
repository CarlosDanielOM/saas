package defense

import "math"

const (
	BaselineDayMs      int64 = 86400_000
	BaselineDueKey           = "follow:defense:baseline:due"
	BaselineCacheTTLMs int64 = 7 * BaselineDayMs
	BaselineSampleDays       = 30
)

// BaselineDay is one ledger aggregation row.
type BaselineDay struct {
	Day     string
	Follows float64
}

// BaselineStream is one completed-stream aggregation row.
type BaselineStream struct {
	Day     string
	Follows float64
	Count   float64
}

// DefenseBaseline matches the JSON written to follow:defense:baseline:<id>.
// Field order is significant for JSON.stringify parity.
type DefenseBaseline struct {
	CalculatedAt    int64    `json:"calculatedAt"`
	AverageDaily    float64  `json:"averageDaily"`
	AverageStream   float64  `json:"averageStream"`
	SampleDays      int      `json:"sampleDays"`
	StreamCount     float64  `json:"streamCount"`
	ExcludedDays    int      `json:"excludedDays"`
	AttackThreshold *float64 `json:"attackThreshold"`
}

// BaselineCacheKey returns follow:defense:baseline:<channelID>.
func BaselineCacheKey(channelID string) string {
	return "follow:defense:baseline:" + channelID
}

// CalculateDefenseBaseline ports calculateDefenseBaseline(days, streams,
// excluded, now).
func CalculateDefenseBaseline(days []BaselineDay, streams []BaselineStream, excluded []string, nowMs int64) DefenseBaseline {
	blocked := make(map[string]struct{}, len(excluded))
	for _, day := range excluded {
		blocked[day] = struct{}{}
	}
	sampleDaySet := make(map[string]struct{})
	dailyFollows := 0.0
	for _, row := range days {
		if _, bad := blocked[row.Day]; bad {
			continue
		}
		sampleDaySet[row.Day] = struct{}{}
		dailyFollows += row.Follows
	}
	streamCount := 0.0
	streamFollows := 0.0
	for _, row := range streams {
		if _, bad := blocked[row.Day]; bad {
			continue
		}
		sampleDaySet[row.Day] = struct{}{}
		streamCount += row.Count
		streamFollows += row.Follows
	}
	denominator := float64(BaselineSampleDays - len(blocked))
	if denominator < 1 {
		denominator = 1
	}
	averageDaily := math.Max(dailyFollows, streamFollows) / denominator
	averageStream := 0.0
	if streamCount != 0 {
		averageStream = streamFollows / streamCount
	}
	sampleDays := len(sampleDaySet)
	var threshold *float64
	if sampleDays >= 7 && streamCount >= 3 {
		value := math.Ceil(math.Max(500, math.Max(2*averageDaily, 2*averageStream)))
		threshold = &value
	}
	return DefenseBaseline{
		CalculatedAt:    nowMs,
		AverageDaily:    averageDaily,
		AverageStream:   averageStream,
		SampleDays:      sampleDays,
		StreamCount:     streamCount,
		ExcludedDays:    len(blocked),
		AttackThreshold: threshold,
	}
}
