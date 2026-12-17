// Package chatlogretention implements the daily chat-log-retention cron worker.
package chatlogretention

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/doc"
	"dimacron/internal/qdrant"
)

const (
	// ChannelPageSize is the Qdrant facet page size for channel listing.
	ChannelPageSize = 10_000
	maxChannelPages = 20
)

// RetentionDays maps each billing tier to its chat-log retention window in days.
var RetentionDays = map[string]int{
	billing.Free:    15,
	billing.Premium: 45,
	billing.Pro:     120,
}

// RetentionClient is the subset of qdrant.Client used by chat-log retention.
type RetentionClient interface {
	Facet(ctx context.Context, collection string, req qdrant.FacetRequest) (qdrant.FacetResult, error)
	Count(ctx context.Context, collection string, req qdrant.CountRequest) (int64, error)
	Delete(ctx context.Context, collection string, req qdrant.DeleteRequest, wait bool) error
}

// TierResolver resolves a channel's retention tier at now. Returning an error
// skips the channel rather than downgrading it to free.
type TierResolver func(ctx context.Context, channelID string, now time.Time) (string, error)

// ChannelListResult holds the sorted channel IDs returned by Qdrant facet pagination.
type ChannelListResult struct {
	Channels  []string
	Truncated bool
}

// ChannelResult records a completed retention pass for one channel.
type ChannelResult struct {
	ChannelID string
	Tier      string
	Cutoff    int64
	Deleted   int64
}

// ChannelOutcome holds either a completed ChannelResult or a skip reason.
type ChannelOutcome struct {
	ChannelID   string
	Result      *ChannelResult
	Skipped     string
	RateLimited bool
}

// RetentionCutoffUnix returns the Unix-second cutoff timestamp for tier at now.
func RetentionCutoffUnix(tier string, now time.Time) (int64, error) {
	days, ok := RetentionDays[tier]
	if !ok {
		return 0, fmt.Errorf("unknown retention tier %q", tier)
	}
	return now.UTC().Unix() - int64(days)*86_400, nil
}

// UTCDay returns the YYYY-MM-DD UTC date string for t.
func UTCDay(t time.Time) string {
	return t.UTC().Format("2006-01-02")
}

// ListChatLogChannels paginates Qdrant's channel_id facet using except filters,
// matching listChatLogChannels in chat_log_retention.qdrant.ts.
func ListChatLogChannels(ctx context.Context, client RetentionClient, pageSize int) (ChannelListResult, error) {
	if pageSize <= 0 {
		pageSize = ChannelPageSize
	}
	raw := make(map[string]struct{})
	for page := 0; page < maxChannelPages; page++ {
		req := qdrant.FacetRequest{
			Key:   "channel_id",
			Limit: pageSize,
			Exact: true,
		}
		if len(raw) > 0 {
			except := make([]string, 0, len(raw))
			for value := range raw {
				except = append(except, value)
			}
			slices.Sort(except)
			req.Filter = &qdrant.Filter{
				Must: []qdrant.Condition{
					{Key: "channel_id", Match: &qdrant.Match{Except: except}},
				},
			}
		}

		res, err := client.Facet(ctx, qdrant.ChatLogsCollection, req)
		if err != nil {
			return ChannelListResult{}, err
		}
		before := len(raw)
		for _, hit := range res.Hits {
			raw[hit.ValueString()] = struct{}{}
		}
		if len(res.Hits) < pageSize || len(raw) == before {
			return ChannelListResult{Channels: cleanChannels(raw), Truncated: false}, nil
		}
	}
	return ChannelListResult{Channels: cleanChannels(raw), Truncated: true}, nil
}

func cleanChannels(raw map[string]struct{}) []string {
	channels := make([]string, 0, len(raw))
	for value := range raw {
		if len(value) > 0 && doc.TrimSpace(value) == value {
			channels = append(channels, value)
		}
	}
	slices.Sort(channels)
	return channels
}

func expiredFilter(channelID string, cutoff int64) *qdrant.Filter {
	cutoffFloat := float64(cutoff)
	return &qdrant.Filter{
		Must: []qdrant.Condition{
			{Key: "channel_id", Match: &qdrant.Match{Value: channelID}},
			{Key: "timestamp", Range: &qdrant.Range{Lt: &cutoffFloat}},
		},
	}
}

// ApplyChannelRetention counts and, when non-zero, deletes points older than
// the tier's cutoff for channelID with wait=true.
func ApplyChannelRetention(ctx context.Context, client RetentionClient, channelID, tier string, now time.Time) (ChannelResult, error) {
	cutoff, err := RetentionCutoffUnix(tier, now)
	if err != nil {
		return ChannelResult{}, err
	}
	filter := expiredFilter(channelID, cutoff)
	count, err := client.Count(ctx, qdrant.ChatLogsCollection, qdrant.CountRequest{
		Filter: filter,
		Exact:  true,
	})
	if err != nil {
		return ChannelResult{}, err
	}
	if count > 0 {
		if err := client.Delete(ctx, qdrant.ChatLogsCollection, qdrant.DeleteRequest{Filter: filter}, true); err != nil {
			return ChannelResult{}, err
		}
	}
	return ChannelResult{
		ChannelID: channelID,
		Tier:      tier,
		Cutoff:    cutoff,
		Deleted:   count,
	}, nil
}

// ProcessRetentionChannel resolves the channel's tier and applies retention.
// If tier resolution fails, the channel is skipped without touching Qdrant.
func ProcessRetentionChannel(ctx context.Context, client RetentionClient, channelID string, now time.Time, resolveTier TierResolver) ChannelOutcome {
	tier, err := resolveTier(ctx, channelID, now)
	if err == nil {
		if _, ok := RetentionDays[tier]; !ok {
			err = fmt.Errorf("unknown retention tier %q", tier)
		}
	}
	if err != nil {
		return ChannelOutcome{
			ChannelID:   channelID,
			Skipped:     "tier: " + describeError(err),
			RateLimited: isRateLimited(err),
		}
	}

	result, err := ApplyChannelRetention(ctx, client, channelID, tier, now)
	if err != nil {
		return ChannelOutcome{
			ChannelID: channelID,
			Skipped:   "qdrant: " + describeError(err),
		}
	}
	return ChannelOutcome{
		ChannelID: channelID,
		Result:    &result,
	}
}

func isRateLimited(err error) bool {
	var billingErr *billing.HTTPError
	if errors.As(err, &billingErr) && billingErr.Status == 429 {
		return true
	}
	var qdrantErr *qdrant.HTTPError
	if errors.As(err, &qdrantErr) && qdrantErr.Status == 429 {
		return true
	}
	return false
}

// describeError returns short, credential-free diagnostics for logs.
func describeError(err error) string {
	if err == nil {
		return "unknown error"
	}
	var billingErr *billing.HTTPError
	if errors.As(err, &billingErr) {
		return fmt.Sprintf("PolarHTTP %d", billingErr.Status)
	}
	var qdrantErr *qdrant.HTTPError
	if errors.As(err, &qdrantErr) {
		return fmt.Sprintf("QdrantHTTP %d", qdrantErr.Status)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "DeadlineExceeded"
	}
	if errors.Is(err, context.Canceled) {
		return "Canceled"
	}
	return doc.LimitRunes(err.Error(), 80)
}
