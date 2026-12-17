package qdrant

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode"

	"dimacron/internal/doc"
)

// ChatLogsCollection is the Qdrant collection holding Twitch chat log points.
const ChatLogsCollection = "twitch_chat_logs"

// RetentionTier is one of the chat-log retention plans.
type RetentionTier string

const (
	TierFree    RetentionTier = "free"
	TierPremium RetentionTier = "premium"
	TierPro     RetentionTier = "pro"
)

// ChatLogRetentionDays matches CHAT_LOG_RETENTION_DAYS in the baseline.
var ChatLogRetentionDays = map[RetentionTier]int64{
	TierFree:    15,
	TierPremium: 45,
	TierPro:     120,
}

// RetentionChannelPage and retentionChannelPages mirror
// RETENTION_CHANNEL_PAGE and RETENTION_CHANNEL_PAGES.
const (
	RetentionChannelPage  int64 = 10_000
	retentionChannelPages       = 20
)

// ParseRetentionTier accepts exactly the three known baseline tiers.
func ParseRetentionTier(value string) (RetentionTier, bool) {
	tier := RetentionTier(value)
	_, ok := ChatLogRetentionDays[tier]
	return tier, ok
}

// RetentionCutoffUnix is floor(now/1000) - days(tier)*86400. Unknown tiers fail
// closed instead of silently deleting with a missing cutoff.
func RetentionCutoffUnix(tier RetentionTier, now time.Time) (int64, error) {
	days, ok := ChatLogRetentionDays[tier]
	if !ok {
		return 0, fmt.Errorf("unknown retention tier %q", string(tier))
	}
	nowSeconds := floorDiv(now.UnixMilli(), 1000)
	return nowSeconds - days*86_400, nil
}

func floorDiv(value, divisor int64) int64 {
	quotient := value / divisor
	if value%divisor != 0 && (value < 0) != (divisor < 0) {
		quotient--
	}
	return quotient
}

// NextUTCMidnight returns the next 00:00 UTC strictly after now.
func NextUTCMidnight(now time.Time) time.Time {
	utc := now.UTC()
	return time.Date(utc.Year(), utc.Month(), utc.Day()+1, 0, 0, 0, 0, time.UTC)
}

// UTCDay formats the UTC calendar day as YYYY-MM-DD.
func UTCDay(date time.Time) string {
	return date.UTC().Format("2006-01-02")
}

// Filter is a Qdrant filter document. Field order matches the JSON emitted by
// the baseline helpers.
type Filter struct {
	Must []Condition `json:"must"`
}

// Condition is one Qdrant field condition.
type Condition struct {
	Key   string `json:"key"`
	Match *Match `json:"match,omitempty"`
	Range *Range `json:"range,omitempty"`
}

// Match is a Qdrant match condition: either an exact value or an exclusion set.
type Match struct {
	Value  *string  `json:"value,omitempty"`
	Except []string `json:"except,omitempty"`
}

// Range is a numeric range condition.
type Range struct {
	Lt *int64 `json:"lt,omitempty"`
}

// FacetArgs are the parameters for one facet request.
type FacetArgs struct {
	Key    string
	Limit  int64
	Filter *Filter
	Exact  bool
}

// FacetHit is one faceted value and optional count.
type FacetHit struct {
	Value any
	Count int64
}

// FacetResult is the Qdrant facet result.
type FacetResult struct {
	Hits []FacetHit
}

// CountArgs are the parameters for one count request.
type CountArgs struct {
	Filter *Filter
	Exact  bool
}

// CountResult is the Qdrant count result.
type CountResult struct {
	Count int64
}

// DeleteArgs are the parameters for one filtered delete request.
type DeleteArgs struct {
	Wait   bool
	Filter *Filter
}

// DeleteResult is the Qdrant delete result.
type DeleteResult struct {
	Status      string
	OperationID int64
}

// RetentionClient isolates the three Qdrant operations retention needs so
// unit tests can supply an in-memory fake.
type RetentionClient interface {
	Facet(ctx context.Context, collection string, args FacetArgs) (FacetResult, error)
	Count(ctx context.Context, collection string, args CountArgs) (CountResult, error)
	Delete(ctx context.Context, collection string, args DeleteArgs) (DeleteResult, error)
}

// ChannelList is the result of listing channels that have chat logs.
type ChannelList struct {
	Channels  []string
	Truncated bool
}

// ChannelRetentionResult is one applied per-channel deletion outcome.
type ChannelRetentionResult struct {
	ChannelID string
	Tier      RetentionTier
	Cutoff    int64
	Deleted   int64
}

// ChannelOutcome is either an applied result or the reason the channel was
// skipped. RateLimited reports Polar HTTP 429 so the caller can pause.
type ChannelOutcome struct {
	ChannelID   string
	Result      *ChannelRetentionResult
	Skipped     string
	RateLimited bool
}

// TierResolver resolves one channel's retention tier. Errors are propagated so
// the channel is skipped and never treated as free.
type TierResolver func(ctx context.Context, channelID string, now time.Time) (RetentionTier, error)

// ListChatLogChannels pages the channel_id facet, excluding raw values already
// seen, up to the page bound. Blank or space-padded values are never returned
// as channels.
func ListChatLogChannels(ctx context.Context, client RetentionClient, pageSize int64) (ChannelList, error) {
	rawValues := make([]string, 0)
	seen := make(map[string]struct{})
	for page := 0; page < retentionChannelPages; page++ {
		args := FacetArgs{Key: "channel_id", Limit: pageSize, Exact: true}
		if len(rawValues) > 0 {
			except := append([]string(nil), rawValues...)
			args.Filter = &Filter{Must: []Condition{{
				Key: "channel_id",
				Match: &Match{
					Except: except,
				},
			}}}
		}
		result, err := client.Facet(ctx, ChatLogsCollection, args)
		if err != nil {
			return ChannelList{}, err
		}
		before := len(rawValues)
		for _, hit := range result.Hits {
			value := facetString(hit.Value)
			if _, ok := seen[value]; !ok {
				seen[value] = struct{}{}
				rawValues = append(rawValues, value)
			}
		}
		channels := validChannels(rawValues)
		if int64(len(result.Hits)) < pageSize || len(rawValues) == before {
			return ChannelList{Channels: channels, Truncated: false}, nil
		}
	}
	return ChannelList{Channels: validChannels(rawValues), Truncated: true}, nil
}

func validChannels(raw []string) []string {
	channels := make([]string, 0, len(raw))
	for _, value := range raw {
		if value != "" && trimJSWhitespace(value) == value {
			channels = append(channels, value)
		}
	}
	sort.Strings(channels)
	return channels
}

// trimJSWhitespace mirrors String.prototype.trim's whitespace definition over
// UTF-8 runes (including the BOM U+FEFF which Go's TrimSpace does not strip).
func trimJSWhitespace(value string) string {
	return strings.TrimFunc(value, isJSWhitespace)
}

func isJSWhitespace(r rune) bool {
	return unicode.IsSpace(r) || r == '\uFEFF'
}

// ExpiredFilter builds the exact channel_id/timestamp filter used for counts
// and deletes.
func ExpiredFilter(channelID string, cutoff int64) Filter {
	value := channelID
	lt := cutoff
	return Filter{Must: []Condition{
		{Key: "channel_id", Match: &Match{Value: &value}},
		{Key: "timestamp", Range: &Range{Lt: &lt}},
	}}
}

// ApplyChannelRetention counts points older than the tier cutoff, then deletes
// them only when the count is positive.
func ApplyChannelRetention(ctx context.Context, client RetentionClient, channelID string, tier RetentionTier, now time.Time) (ChannelRetentionResult, error) {
	cutoff, err := RetentionCutoffUnix(tier, now)
	if err != nil {
		return ChannelRetentionResult{}, err
	}
	filter := ExpiredFilter(channelID, cutoff)
	count, err := client.Count(ctx, ChatLogsCollection, CountArgs{Filter: &filter, Exact: true})
	if err != nil {
		return ChannelRetentionResult{}, err
	}
	if count.Count > 0 {
		if _, err := client.Delete(ctx, ChatLogsCollection, DeleteArgs{Wait: true, Filter: &filter}); err != nil {
			return ChannelRetentionResult{}, err
		}
	}
	return ChannelRetentionResult{
		ChannelID: channelID,
		Tier:      tier,
		Cutoff:    cutoff,
		Deleted:   count.Count,
	}, nil
}

// ProcessRetentionChannel resolves the tier and applies deletion. Resolution
// failures skip the channel without touching Qdrant. Errors are returned as a
// skipped outcome, never as a default free tier.
func ProcessRetentionChannel(ctx context.Context, client RetentionClient, channelID string, now time.Time, resolve TierResolver) ChannelOutcome {
	outcome := ChannelOutcome{ChannelID: channelID}
	tier, err := resolve(ctx, channelID, now)
	if err == nil {
		if _, ok := ChatLogRetentionDays[tier]; !ok {
			err = fmt.Errorf("Unknown retention tier %s", string(tier))
		}
	}
	if err != nil {
		outcome.Skipped = "tier: " + DescribeError(err)
		outcome.RateLimited = errorStatus(err) == 429
		return outcome
	}
	result, err := ApplyChannelRetention(ctx, client, channelID, tier, now)
	if err != nil {
		outcome.Skipped = "qdrant: " + DescribeError(err)
		return outcome
	}
	outcome.Result = &result
	return outcome
}

// DescribeError returns at most 80 runes of credential-free error text: the
// error name plus HTTP status when one is available, mirroring describeError
// in the baseline.
func DescribeError(err error) string {
	if err == nil {
		return "unknown error"
	}
	name := "Error"
	var named interface{ ErrorName() string }
	if errors.As(err, &named) {
		if value := named.ErrorName(); value != "" {
			name = value
		}
	}
	var statusErr interface{ StatusCode() int }
	if errors.As(err, &statusErr) {
		if status := statusErr.StatusCode(); status != 0 {
			name = fmt.Sprintf("%s %d", name, status)
		}
	} else if status := errorStatus(err); status != 0 {
		name = fmt.Sprintf("%s %d", name, status)
	}
	return doc.LimitRunes(name, 80)
}

func errorStatus(err error) int {
	if err == nil {
		return 0
	}
	var coder interface{ StatusCode() int }
	if errors.As(err, &coder) {
		return coder.StatusCode()
	}
	var httpCoder interface{ HTTPStatus() int }
	if errors.As(err, &httpCoder) {
		return httpCoder.HTTPStatus()
	}
	var statusCoder interface{ Status() int }
	if errors.As(err, &statusCoder) {
		return statusCoder.Status()
	}
	// The shared Polar integration's APIError exposes Status as a field and
	// polar.StatusCode as a package helper; read the field without importing
	// the integration package from this low-level HTTP client.
	rv := reflect.ValueOf(err)
	for rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return 0
		}
		rv = rv.Elem()
	}
	if rv.IsValid() && rv.Kind() == reflect.Struct {
		field := rv.FieldByName("Status")
		if field.IsValid() && field.CanInterface() {
			switch status := field.Interface().(type) {
			case int:
				return status
			case int32:
				return int(status)
			case int64:
				return int(status)
			}
		}
	}
	return 0
}
