package analytics

import (
	"context"
	"strings"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/core"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// MetricInput is incrementSessionMetricAtEventTime's input. A zero
// OccurredAt means now.
type MetricInput struct {
	ChannelID, EventKey, Field string // Field: bits, subs or follows
	OccurredAt                 time.Time
	Quantity                   float64
}

// MetricResult reports what an increment did.
type MetricResult int

const (
	MetricIgnored MetricResult = iota // unkeyed and no covering session
	MetricApplied
	MetricAlreadyApplied
)

// IncrementSessionMetric adds an event-time metric to the session covering
// it, at most once per event key. Absence alone, even with an older closed
// session, cannot prove an offline window: keyed events then wait.
func (s *Service) IncrementSessionMetric(ctx context.Context, in MetricInput) (MetricResult, error) {
	plain, journaled, err := s.sessions(ctx)
	if err != nil {
		return MetricIgnored, err
	}
	occurredAt := in.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = s.now()
	}
	occurredAt = activity.Millis(occurredAt)
	filter := bson.D{{Key: "channelID", Value: in.ChannelID}, {Key: "started_at", Value: bson.D{{Key: "$lte", Value: occurredAt}}},
		{Key: "$or", Value: bson.A{bson.D{{Key: "ended_at", Value: nil}}, bson.D{{Key: "ended_at", Value: bson.D{{Key: "$gte", Value: occurredAt}}}}}}}
	update := bson.D{{Key: "$inc", Value: bson.D{{Key: in.Field, Value: activity.Num(in.Quantity)}}}}
	collection := plain
	if in.EventKey != "" {
		receipt := bson.D{{Key: "channelID", Value: in.ChannelID}, {Key: "applied_domain_event_keys", Value: in.EventKey}}
		// Check outside the time window too: later lifecycle corrections can move its bounds.
		if done, err := hasReceipt(ctx, plain, receipt); err != nil || done {
			if done {
				return MetricAlreadyApplied, nil
			}
			return MetricIgnored, err
		}
		// Pin the newest session before applying the receipt guard, so a racing
		// duplicate cannot fall through to an older session at a shared boundary.
		target, err := findSession(ctx, plain, filter, options.FindOne().SetSort(bson.D{{Key: "started_at", Value: -1}}).SetProjection(bson.D{{Key: "_id", Value: 1}}))
		if err != nil {
			return MetricIgnored, err
		}
		if target != nil {
			filter = append(filter, bson.E{Key: "_id", Value: target.ID},
				bson.E{Key: "applied_domain_event_keys", Value: bson.D{{Key: "$ne", Value: in.EventKey}}})
			update = append(update, bson.E{Key: "$addToSet", Value: bson.D{{Key: "applied_domain_event_keys", Value: in.EventKey}}})
			collection = journaled
		} else {
			filter = nil
		}
	}
	update = append(update, bson.E{Key: "$set", Value: s.updated(bson.D{})})
	var session *sessionDoc
	if filter != nil {
		if session, err = findAndModify(ctx, collection, filter, update, false, bson.D{{Key: "started_at", Value: -1}}); err != nil {
			return MetricIgnored, err
		}
	}
	// Historical/unkeyed callers intentionally ignore metrics in offline windows.
	if in.EventKey == "" {
		if session != nil {
			return MetricApplied, nil
		}
		return MetricIgnored, nil
	}
	if session != nil {
		return MetricApplied, nil
	}
	if done, err := hasReceipt(ctx, plain, bson.D{{Key: "channelID", Value: in.ChannelID}, {Key: "applied_domain_event_keys", Value: in.EventKey}}); err != nil || done {
		if done {
			return MetricAlreadyApplied, nil
		}
		return MetricIgnored, err
	}
	return MetricIgnored, domain.Missing("metric-session:" + in.ChannelID + ":" + activity.ISO(occurredAt))
}

func (s *Service) recordMetric(ctx context.Context, function string, in MetricInput, fields core.Fields) error {
	if _, err := s.IncrementSessionMetric(ctx, in); err != nil {
		if !isMissing(err) {
			s.logError(function, fields)
		}
		return err
	}
	return nil
}

// RecordStreamBits is recordStreamBitsEvent.
func (s *Service) RecordStreamBits(ctx context.Context, channelID string, bits float64, occurredAt time.Time, eventKey string) error {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return nil
	}
	bits = toPositiveInteger(bits, 0)
	if bits <= 0 {
		return nil
	}
	return s.recordMetric(ctx, "recordStreamBitsEvent", MetricInput{ChannelID: channelID, EventKey: eventKey, Field: "bits", OccurredAt: occurredAt, Quantity: bits},
		core.Fields{"bits": bits})
}

// RecordStreamSub is recordStreamSubEvent.
func (s *Service) RecordStreamSub(ctx context.Context, channelID string, quantity float64, tier *string, occurredAt time.Time, eventKey string) error {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return nil
	}
	quantity = max(1, toPositiveInteger(quantity, 1))
	raw := ""
	if tier != nil {
		raw = *tier
	}
	if err := s.recordMetric(ctx, "recordStreamSubEvent", MetricInput{ChannelID: channelID, EventKey: eventKey, Field: "subs", OccurredAt: occurredAt, Quantity: quantity},
		core.Fields{"quantity": quantity}); err != nil {
		return err
	}
	if normalizeSubTier(raw) == "unknown" && raw != "" {
		s.env.Log.Warn("Unknown subscription tier while recording stream analytics", core.Fields{"worker": "stream_analytics", "function": "recordStreamSubEvent"})
	}
	return nil
}

// RecordStreamFollow is recordStreamFollowEvent.
func (s *Service) RecordStreamFollow(ctx context.Context, channelID string, occurredAt time.Time, eventKey string) error {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return nil
	}
	return s.recordMetric(ctx, "recordStreamFollowEvent", MetricInput{ChannelID: channelID, EventKey: eventKey, Field: "follows", OccurredAt: occurredAt, Quantity: 1}, nil)
}

func normalizeSubTier(tier string) string {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case "prime", "1000", "tier1":
		return "tier1"
	case "2000", "tier2":
		return "tier2"
	case "3000", "tier3":
		return "tier3"
	}
	return "unknown"
}
