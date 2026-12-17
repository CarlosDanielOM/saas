package ttsusage

import (
	"context"
	"time"

	"dimacron/internal/tts"
)

// DeliveryResult is the worker's view of one Polar send or flush attempt.
type DeliveryResult struct {
	Recorded bool
	Queued   bool
	Message  string
}

// HealthCounts is the pending collection state reported in worker health.
type HealthCounts struct {
	Backlog int64
	Queued  int64
	Oldest  *time.Time
}

// Dependencies are the bounded store operations one delivery pass needs.
type Dependencies interface {
	ClaimDue(ctx context.Context, now, leaseUntil time.Time) (*tts.PendingUsage, error)
	Reschedule(ctx context.Context, id string, at time.Time, lastError *string) error
	MarkQueued(ctx context.Context, id string, at time.Time, lastError string) error
	Remove(ctx context.Context, id string) error
	LookupGeneration(ctx context.Context, generationID string) (tts.GenerationLookup, error)
	Send(ctx context.Context, row *tts.PendingUsage, costUSD float64) DeliveryResult
	Flush(ctx context.Context, row *tts.PendingUsage) DeliveryResult
	Log(ctx context.Context, level, message string, details map[string]any)
	Now() time.Time
	Health(ctx context.Context) (HealthCounts, error)
}

// PassResult is one bounded pass over due pending lines.
type PassResult struct {
	Events int
	Failed bool
	More   bool
}

// Service contains the delivery decisions over local interfaces.
type Service struct {
	deps      Dependencies
	batchSize int
}

func NewService(deps Dependencies, batchSize int) *Service {
	if batchSize <= 0 {
		batchSize = defaultBatch
	}
	return &Service{deps: deps, batchSize: batchSize}
}

// Pass runs one bounded pass over due rows. Re-sending is safe: Polar dedupes
// by entry and the local debit is per entry.
func (s *Service) Pass(ctx context.Context) (PassResult, error) {
	claimed := 0
	sent := 0
	fromProvider := 0
	failed := false

	for claimed < s.batchSize {
		now := s.deps.Now()
		row, err := s.deps.ClaimDue(ctx, now, now.Add(tts.ClaimLease))
		if err != nil {
			return PassResult{Events: claimed, Failed: failed}, err
		}
		if row == nil {
			break
		}
		claimed++

		if row.Queued {
			// The event (with its cost) already waits in the durable queue;
			// nothing else flushes it if the channel goes quiet, so keep
			// flushing until Polar has it.
			flushed := s.deps.Flush(ctx, row)
			if flushed.Recorded {
				if err := s.deps.Remove(ctx, row.ID); err != nil {
					return PassResult{Events: claimed, Failed: failed}, err
				}
				sent++
			} else {
				failed = true
				message := nonEmpty(flushed.Message, "Polar flush failed")
				if err := s.deps.Reschedule(ctx, row.ID, now.Add(tts.DeliveryRetry), stringPointer(message)); err != nil {
					return PassResult{Events: claimed, Failed: failed}, err
				}
			}
			continue
		}

		age := now.Sub(row.OccurredAt)
		lookup, err := s.deps.LookupGeneration(ctx, row.GenerationID)
		if err != nil {
			return PassResult{Events: claimed, Failed: failed}, err
		}

		var costUSD float64
		switch lookup.Status {
		case tts.LookupFound:
			costUSD = lookup.CostUSD
			fromProvider++
		case tts.LookupPending, tts.LookupFailed:
			if age < tts.LookupGiveUp {
				if lookup.Status == tts.LookupFailed {
					failed = true
				}
				var lastError *string
				if lookup.Status == tts.LookupFailed {
					lastError = stringPointer(lookup.Message)
				}
				if err := s.deps.Reschedule(ctx, row.ID, now.Add(tts.LookupRetry), lastError); err != nil {
					return PassResult{Events: claimed, Failed: failed}, err
				}
				continue
			}
			costUSD = tts.ListPriceCostUSD(row.Provider, row.Backend, row.Bytes)
			reason := "generation not found"
			if lookup.Status == tts.LookupFailed {
				reason = lookup.Message
			}
			s.deps.Log(ctx, "error", "OpenRouter never reported this voice line; using the list price", map[string]any{
				"channelID":    row.ChannelID,
				"entryId":      row.EntryID,
				"generationId": row.GenerationID,
				"costUsd":      costUSD,
				"reason":       reason,
			})
		default:
			failed = true
			message := nonEmpty(lookup.Message, "OpenRouter generation lookup failed")
			if err := s.deps.Reschedule(ctx, row.ID, now.Add(tts.LookupRetry), stringPointer(message)); err != nil {
				return PassResult{Events: claimed, Failed: failed}, err
			}
			continue
		}

		delivery := s.deps.Send(ctx, row, costUSD)
		if delivery.Recorded {
			if err := s.deps.Remove(ctx, row.ID); err != nil {
				return PassResult{Events: claimed, Failed: failed}, err
			}
			sent++
			continue
		}

		failed = true
		retryAt := now.Add(tts.DeliveryRetry)
		message := nonEmpty(delivery.Message, "Polar ingest failed")
		// Queued: the event and its cost are fixed now; later passes only
		// flush the queue.
		if delivery.Queued {
			if err := s.deps.MarkQueued(ctx, row.ID, retryAt, message); err != nil {
				return PassResult{Events: claimed, Failed: failed}, err
			}
		} else {
			if err := s.deps.Reschedule(ctx, row.ID, retryAt, stringPointer(message)); err != nil {
				return PassResult{Events: claimed, Failed: failed}, err
			}
		}
		logMessage := "Voice usage could not be sent to Polar; retrying"
		if delivery.Queued {
			logMessage = "Polar unavailable; the voice usage waits in the durable queue"
		}
		var errorValue any
		if delivery.Message != "" {
			errorValue = delivery.Message
		}
		s.deps.Log(ctx, "error", logMessage, map[string]any{
			"channelID": row.ChannelID,
			"entryId":   row.EntryID,
			"attempts":  row.Attempts,
			"error":     errorValue,
		})
	}

	if sent > 0 {
		s.deps.Log(ctx, "info", "Voice usage sent with provider cost", map[string]any{
			"count":        sent,
			"fromProvider": fromProvider,
		})
	}
	return PassResult{Events: claimed, Failed: failed, More: claimed == s.batchSize}, nil
}

// Health reports the pending collection backlog without inventing values.
func (s *Service) Health(ctx context.Context) (map[string]any, error) {
	counts, err := s.deps.Health(ctx)
	if err != nil {
		return nil, err
	}
	var oldestAge any
	if counts.Oldest != nil {
		oldestAge = s.deps.Now().Sub(*counts.Oldest).Milliseconds()
	}
	return map[string]any{
		"backlog_lines": counts.Backlog,
		"queued_lines":  counts.Queued,
		"oldest_age_ms": oldestAge,
	}, nil
}

func nonEmpty(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func stringPointer(value string) *string {
	return &value
}
