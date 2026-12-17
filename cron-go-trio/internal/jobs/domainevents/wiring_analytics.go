package domainevents

import "dimacron/internal/analytics"

func init() {
	Bind("stream-timeline-v1", analytics.Timeline)
	Bind("stream-analytics-v1", analytics.Analytics)
}
