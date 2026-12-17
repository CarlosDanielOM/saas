package tts

import "time"

// PendingUsage is the part of a `tts_usage_pending` document the delivery
// worker reads. A row stays in the collection until Polar has recorded its
// ai_usage event.
type PendingUsage struct {
	ID           string
	EntryID      string
	ChannelID    string
	CustomerID   string
	Provider     string
	Backend      string
	GenerationID string
	Bytes        int64
	Characters   int64
	Credits      int64
	Usage        map[string]any
	OccurredAt   time.Time
	Attempts     int64
	Queued       bool
}
