package qdrant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type fakeRetentionClient struct {
	facetFn  func(ctx context.Context, collection string, args FacetArgs) (FacetResult, error)
	countFn  func(ctx context.Context, collection string, args CountArgs) (CountResult, error)
	deleteFn func(ctx context.Context, collection string, args DeleteArgs) (DeleteResult, error)

	facetCalls  int
	countCalls  int
	deleteCalls int
	facetArgs   []FacetArgs
	countArgs   []CountArgs
	deleteArgs  []DeleteArgs
}

func (f *fakeRetentionClient) Facet(ctx context.Context, collection string, args FacetArgs) (FacetResult, error) {
	f.facetCalls++
	f.facetArgs = append(f.facetArgs, args)
	if f.facetFn != nil {
		return f.facetFn(ctx, collection, args)
	}
	return FacetResult{}, nil
}

func (f *fakeRetentionClient) Count(ctx context.Context, collection string, args CountArgs) (CountResult, error) {
	f.countCalls++
	f.countArgs = append(f.countArgs, args)
	if f.countFn != nil {
		return f.countFn(ctx, collection, args)
	}
	return CountResult{}, nil
}

func (f *fakeRetentionClient) Delete(ctx context.Context, collection string, args DeleteArgs) (DeleteResult, error) {
	f.deleteCalls++
	f.deleteArgs = append(f.deleteArgs, args)
	if f.deleteFn != nil {
		return f.deleteFn(ctx, collection, args)
	}
	return DeleteResult{}, nil
}

func TestRetentionCutoffsScheduleAndDay(t *testing.T) {
	if RetentionChannelPage != 10_000 || retentionChannelPages != 20 {
		t.Fatalf("page constants = %d/%d", RetentionChannelPage, retentionChannelPages)
	}
	if ChatLogRetentionDays[TierFree] != 15 || ChatLogRetentionDays[TierPremium] != 45 || ChatLogRetentionDays[TierPro] != 120 {
		t.Fatalf("days = %#v", ChatLogRetentionDays)
	}
	now := time.Date(2026, 12, 10, 0, 0, 0, 987_654_321, time.UTC)
	for tier, days := range ChatLogRetentionDays {
		cutoff, err := RetentionCutoffUnix(tier, now)
		if err != nil {
			t.Fatalf("RetentionCutoffUnix(%s): %v", tier, err)
		}
		want := now.Unix() - days*86_400
		if cutoff != want {
			t.Fatalf("cutoff(%s) = %d, want %d", tier, cutoff, want)
		}
	}
	if _, err := RetentionCutoffUnix(RetentionTier("enterprise"), now); err == nil {
		t.Fatal("unknown tier must fail closed")
	}
	if tier, ok := ParseRetentionTier("premium"); !ok || tier != TierPremium {
		t.Fatalf("ParseRetentionTier = %q, %v", tier, ok)
	}
	if _, ok := ParseRetentionTier("Premium"); ok {
		t.Fatal("tier parsing is exact")
	}

	// JS Math.floor(now.getTime()/1000) on a pre-epoch fractional instant.
	beforeEpoch := time.Unix(-2, 500_000_000).UTC() // -1.5 s before epoch in ms
	cutoff, err := RetentionCutoffUnix(TierFree, beforeEpoch)
	if err != nil {
		t.Fatalf("before epoch cutoff: %v", err)
	}
	if want := int64(-2) - 15*86_400; cutoff != want {
		t.Fatalf("before epoch cutoff = %d, want %d", cutoff, want)
	}

	if got := NextUTCMidnight(time.Date(2026, 12, 9, 23, 59, 59, 900_000_000, time.UTC)); !got.Equal(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("next midnight from 23:59:59.9 = %s", got)
	}
	if got := NextUTCMidnight(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)); !got.Equal(time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("next midnight from exact midnight = %s", got)
	}
	// 2026-12-09 20:00 at UTC-5 is 2026-12-10 01:00 UTC, so the next UTC
	// midnight is 2026-12-11 00:00 UTC (the local calendar day is behind UTC).
	west := time.Date(2026, 12, 9, 20, 0, 0, 0, time.FixedZone("UTC-5", -5*3600))
	if got := NextUTCMidnight(west); !got.Equal(time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("next midnight from west offset instant = %s", got)
	}
	if got := UTCDay(west); got != "2026-12-10" {
		t.Fatalf("UTCDay west = %q", got)
	}
	// 2026-12-10 01:00 at UTC+2 is 2026-12-09 23:00 UTC, so the next UTC
	// midnight is 2026-12-10 00:00 UTC (the local calendar day is ahead of UTC).
	east := time.Date(2026, 12, 10, 1, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))
	if got := NextUTCMidnight(east); !got.Equal(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("next midnight from east offset instant = %s", got)
	}
	if got := UTCDay(east); got != "2026-12-09" {
		t.Fatalf("UTCDay east = %q", got)
	}
	if got := UTCDay(time.Date(2026, 12, 9, 23, 59, 0, 0, time.FixedZone("UTC+2", 2*3600))); got != "2026-12-09" {
		t.Fatalf("UTCDay = %q", got)
	}
}

func TestListChatLogChannelsPagesWithExceptFilterAndUTF8(t *testing.T) {
	all := []string{"b", "a", "", " ", " b", "café", "日本語", "b"}
	client := &fakeRetentionClient{}
	client.facetFn = func(_ context.Context, collection string, args FacetArgs) (FacetResult, error) {
		if collection != ChatLogsCollection {
			t.Fatalf("collection = %q", collection)
		}
		except := map[string]bool{}
		if args.Filter != nil {
			if len(args.Filter.Must) != 1 {
				t.Fatalf("filter = %#v", args.Filter)
			}
			condition := args.Filter.Must[0]
			if condition.Key != "channel_id" || condition.Match == nil || len(condition.Match.Except) == 0 || condition.Match.Value != nil || condition.Range != nil {
				t.Fatalf("condition = %#v", condition)
			}
			for _, value := range condition.Match.Except {
				except[value] = true
			}
		}
		var hits []FacetHit
		for i := 0; i < len(all) && int64(len(hits)) < args.Limit; i++ {
			if except[all[i]] {
				continue
			}
			hits = append(hits, FacetHit{Value: all[i], Count: 1})
		}
		return FacetResult{Hits: hits}, nil
	}
	list, err := ListChatLogChannels(context.Background(), client, 3)
	if err != nil {
		t.Fatalf("ListChatLogChannels: %v", err)
	}
	want := []string{"a", "b", "café", "日本語"}
	if list.Truncated || fmt.Sprintf("%q", list.Channels) != fmt.Sprintf("%q", want) {
		t.Fatalf("list = %#v, want channels %#v", list, want)
	}
	if client.facetCalls != 3 {
		t.Fatalf("facet calls = %d", client.facetCalls)
	}
	// The raw values (including blank and padded ones) are excluded in insertion
	// order on the next page.
	if client.facetArgs[0].Filter != nil {
		t.Fatalf("first filter = %#v", client.facetArgs[0].Filter)
	}
	wantExceptPage2 := []string{"b", "a", ""}
	if got := client.facetArgs[1].Filter.Must[0].Match.Except; fmt.Sprintf("%q", got) != fmt.Sprintf("%q", wantExceptPage2) {
		t.Fatalf("page2 except = %#v, want %#v", got, wantExceptPage2)
	}
	wantExceptPage3 := []string{"b", "a", "", " ", " b", "café"}
	if got := client.facetArgs[2].Filter.Must[0].Match.Except; fmt.Sprintf("%q", got) != fmt.Sprintf("%q", wantExceptPage3) {
		t.Fatalf("page3 except = %#v, want %#v", got, wantExceptPage3)
	}
	for _, args := range client.facetArgs {
		if args.Key != "channel_id" || args.Limit != 3 || !args.Exact {
			t.Fatalf("facet args = %#v", args)
		}
	}
}

func TestListChatLogChannelsTruncatedAtPageBound(t *testing.T) {
	client := &fakeRetentionClient{}
	client.facetFn = func(_ context.Context, _ string, args FacetArgs) (FacetResult, error) {
		except := map[string]bool{}
		if args.Filter != nil {
			for _, value := range args.Filter.Must[0].Match.Except {
				except[value] = true
			}
		}
		hits := make([]FacetHit, 0, args.Limit)
		for index := 0; index < 1000 && int64(len(hits)) < args.Limit; index++ {
			value := fmt.Sprintf("chan-%03d", index)
			if except[value] {
				continue
			}
			hits = append(hits, FacetHit{Value: value, Count: 1})
		}
		return FacetResult{Hits: hits}, nil
	}
	list, err := ListChatLogChannels(context.Background(), client, 2)
	if err != nil {
		t.Fatalf("ListChatLogChannels: %v", err)
	}
	if !list.Truncated || len(list.Channels) != 40 || client.facetCalls != retentionChannelPages {
		t.Fatalf("truncated=%v channels=%d calls=%d", list.Truncated, len(list.Channels), client.facetCalls)
	}
	if got := len(client.facetArgs[retentionChannelPages-1].Filter.Must[0].Match.Except); got != 38 {
		t.Fatalf("last page except length = %d", got)
	}
	if list.Channels[0] != "chan-000" || list.Channels[39] != "chan-039" {
		t.Fatalf("channel bounds = %q ... %q", list.Channels[0], list.Channels[39])
	}
}

func TestListChatLogChannelsStopsOnNoNewValuesAndRetriesNothing(t *testing.T) {
	calls := 0
	client := &fakeRetentionClient{facetFn: func(_ context.Context, _ string, _ FacetArgs) (FacetResult, error) {
		calls++
		return FacetResult{Hits: []FacetHit{{Value: "a", Count: 2}, {Value: " ", Count: 1}}}, nil
	}}
	list, err := ListChatLogChannels(context.Background(), client, 2)
	if err != nil {
		t.Fatalf("ListChatLogChannels: %v", err)
	}
	if list.Truncated || len(list.Channels) != 1 || list.Channels[0] != "a" || calls != 2 {
		t.Fatalf("list=%#v calls=%d", list, calls)
	}

	failing := &fakeRetentionClient{facetFn: func(context.Context, string, FacetArgs) (FacetResult, error) {
		return FacetResult{}, errors.New("qdrant unavailable")
	}}
	if _, err := ListChatLogChannels(context.Background(), failing, 2); err == nil {
		t.Fatal("facet failure must be returned")
	}
}

func TestApplyChannelRetentionCountsThenDeletesExactFilter(t *testing.T) {
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	client := &fakeRetentionClient{}
	client.countFn = func(_ context.Context, collection string, args CountArgs) (CountResult, error) {
		if collection != ChatLogsCollection || !args.Exact || args.Filter == nil {
			t.Fatalf("count args = %q %#v", collection, args)
		}
		return CountResult{Count: 3}, nil
	}
	result, err := ApplyChannelRetention(context.Background(), client, "a", TierPremium, now)
	if err != nil {
		t.Fatalf("ApplyChannelRetention: %v", err)
	}
	wantCutoff := now.Unix() - 45*86_400
	if result.ChannelID != "a" || result.Tier != TierPremium || result.Cutoff != wantCutoff || result.Deleted != 3 {
		t.Fatalf("result = %#v", result)
	}
	if client.countCalls != 1 || client.deleteCalls != 1 {
		t.Fatalf("count/delete calls = %d/%d", client.countCalls, client.deleteCalls)
	}
	wantFilter := ExpiredFilter("a", wantCutoff)
	gotCountFilter, _ := json.Marshal(client.countArgs[0].Filter)
	wantFilterJSON, _ := json.Marshal(wantFilter)
	if string(gotCountFilter) != string(wantFilterJSON) {
		t.Fatalf("count filter = %s, want %s", gotCountFilter, wantFilterJSON)
	}
	if !client.deleteArgs[0].Wait || client.deleteArgs[0].Filter == nil {
		t.Fatalf("delete args = %#v", client.deleteArgs[0])
	}
	gotDeleteFilter, _ := json.Marshal(client.deleteArgs[0].Filter)
	if string(gotDeleteFilter) != string(wantFilterJSON) {
		t.Fatalf("delete filter = %s, want %s", gotDeleteFilter, wantFilterJSON)
	}
	if string(wantFilterJSON) != fmt.Sprintf(`{"must":[{"key":"channel_id","match":{"value":"a"}},{"key":"timestamp","range":{"lt":%d}}]}`, wantCutoff) {
		t.Fatalf("filter JSON order = %s", wantFilterJSON)
	}

	// Zero count must not issue a delete request.
	client = &fakeRetentionClient{countFn: func(context.Context, string, CountArgs) (CountResult, error) {
		return CountResult{Count: 0}, nil
	}}
	result, err = ApplyChannelRetention(context.Background(), client, "b", TierFree, now)
	if err != nil || result.Deleted != 0 || client.deleteCalls != 0 || client.countCalls != 1 {
		t.Fatalf("zero count: result=%#v err=%v deleteCalls=%d", result, err, client.deleteCalls)
	}

	// Unknown tier never touches Qdrant.
	client = &fakeRetentionClient{}
	if _, err := ApplyChannelRetention(context.Background(), client, "a", RetentionTier("vip"), now); err == nil {
		t.Fatal("unknown tier must fail")
	}
	if client.countCalls != 0 || client.deleteCalls != 0 {
		t.Fatalf("unknown tier touched Qdrant: count=%d delete=%d", client.countCalls, client.deleteCalls)
	}

	// Count and delete errors propagate and do not fabricate a result.
	client = &fakeRetentionClient{countFn: func(context.Context, string, CountArgs) (CountResult, error) {
		return CountResult{}, errors.New("count failed")
	}}
	if _, err := ApplyChannelRetention(context.Background(), client, "a", TierFree, now); err == nil || client.deleteCalls != 0 {
		t.Fatalf("count error: err=%v deleteCalls=%d", err, client.deleteCalls)
	}
	client = &fakeRetentionClient{
		countFn: func(context.Context, string, CountArgs) (CountResult, error) { return CountResult{Count: 2}, nil },
		deleteFn: func(context.Context, string, DeleteArgs) (DeleteResult, error) {
			return DeleteResult{}, errors.New("delete failed")
		},
	}
	if _, err := ApplyChannelRetention(context.Background(), client, "a", TierFree, now); err == nil || client.deleteCalls != 1 {
		t.Fatalf("delete error: err=%v deleteCalls=%d", err, client.deleteCalls)
	}
}

func TestExpiredFilterKeepsZeroCutoff(t *testing.T) {
	filter := ExpiredFilter("cha-日本", 0)
	encoded, err := json.Marshal(filter)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	want := `{"must":[{"key":"channel_id","match":{"value":"cha-日本"}},{"key":"timestamp","range":{"lt":0}}]}`
	if string(encoded) != want {
		t.Fatalf("filter = %s, want %s", encoded, want)
	}
}

func TestProcessRetentionChannelFailsClosed(t *testing.T) {
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	untouched := &fakeRetentionClient{}
	if outcome := ProcessRetentionChannel(context.Background(), untouched, "a", now, func(context.Context, string, time.Time) (RetentionTier, error) {
		return "", errors.New("Mongo unreachable")
	}); outcome.Result != nil || outcome.Skipped != "tier: Error" || outcome.RateLimited {
		t.Fatalf("plain resolver error outcome = %#v", outcome)
	}
	if outcome := ProcessRetentionChannel(context.Background(), untouched, "a", now, func(context.Context, string, time.Time) (RetentionTier, error) {
		return "", &RequestError{Name: "Error", Status: 429, Message: "rate limited"}
	}); outcome.Result != nil || outcome.Skipped != "tier: Error 429" || !outcome.RateLimited {
		t.Fatalf("429 resolver outcome = %#v", outcome)
	}
	if outcome := ProcessRetentionChannel(context.Background(), untouched, "a", now, func(context.Context, string, time.Time) (RetentionTier, error) {
		return RetentionTier("enterprise"), nil
	}); outcome.Result != nil || outcome.Skipped != "tier: Error" || outcome.RateLimited {
		t.Fatalf("unknown tier outcome = %#v", outcome)
	}
	if untouched.facetCalls != 0 || untouched.countCalls != 0 || untouched.deleteCalls != 0 {
		t.Fatalf("skipped tiers touched Qdrant: facet=%d count=%d delete=%d", untouched.facetCalls, untouched.countCalls, untouched.deleteCalls)
	}

	// Resolved tier applies the retention and returns the result.
	applied := &fakeRetentionClient{countFn: func(context.Context, string, CountArgs) (CountResult, error) {
		return CountResult{Count: 4}, nil
	}}
	outcome := ProcessRetentionChannel(context.Background(), applied, "a", now, func(context.Context, string, time.Time) (RetentionTier, error) {
		return TierPro, nil
	})
	if outcome.Skipped != "" || outcome.RateLimited || outcome.Result == nil || outcome.Result.Deleted != 4 || outcome.Result.Tier != TierPro {
		t.Fatalf("applied outcome = %#v", outcome)
	}

	// Qdrant failures are skipped, never treated as zero deletions or rate limits.
	countErr := &fakeRetentionClient{countFn: func(context.Context, string, CountArgs) (CountResult, error) {
		return CountResult{}, &RequestError{Name: "QdrantClientUnexpectedResponseError", Status: 503}
	}}
	outcome = ProcessRetentionChannel(context.Background(), countErr, "a", now, func(context.Context, string, time.Time) (RetentionTier, error) {
		return TierFree, nil
	})
	if outcome.Result != nil || outcome.Skipped != "qdrant: QdrantClientUnexpectedResponseError 503" || outcome.RateLimited {
		t.Fatalf("qdrant error outcome = %#v", outcome)
	}
	deleteErr := &fakeRetentionClient{
		countFn: func(context.Context, string, CountArgs) (CountResult, error) { return CountResult{Count: 1}, nil },
		deleteFn: func(context.Context, string, DeleteArgs) (DeleteResult, error) {
			return DeleteResult{}, errors.New("connection refused")
		},
	}
	outcome = ProcessRetentionChannel(context.Background(), deleteErr, "a", now, func(context.Context, string, time.Time) (RetentionTier, error) {
		return TierFree, nil
	})
	if outcome.Result != nil || outcome.Skipped != "qdrant: Error" {
		t.Fatalf("qdrant delete error outcome = %#v", outcome)
	}
}

func TestDescribeErrorLimitsRunesAndNeverIncludesMessage(t *testing.T) {
	longName := strings.Repeat("é", 100)
	err := &RequestError{Name: longName, Message: "token=secret-value"}
	got := DescribeError(err)
	if runes := []rune(got); len(runes) != 80 {
		t.Fatalf("len(runes) = %d", len(runes))
	}
	if strings.Contains(got, "secret") {
		t.Fatalf("DescribeError leaked error message: %q", got)
	}
	if got := DescribeError(nil); got != "unknown error" {
		t.Fatalf("DescribeError(nil) = %q", got)
	}
}

func TestValidChannelsAndFacetString(t *testing.T) {
	raw := []string{"", " ", "\uFEFFchan\uFEFF", "café", "日本語", "a b", "trail ", "emoji😀", "\u00A0nbsp"}
	got := validChannels(raw)
	want := []string{"a b", "café", "emoji😀", "日本語"}
	if fmt.Sprintf("%q", got) != fmt.Sprintf("%q", want) {
		t.Fatalf("validChannels = %#v, want %#v", got, want)
	}
	cases := map[string]any{
		"":        nil,
		"1":       float64(1),
		"true":    true,
		"false":   false,
		"日本語":     "日本語",
		"1234567": int64(1234567),
	}
	for wantValue, input := range cases {
		if gotValue := facetString(input); gotValue != wantValue {
			t.Fatalf("facetString(%#v) = %q, want %q", input, gotValue, wantValue)
		}
	}
	if got := facetString(float64(0)); got != "0" {
		t.Fatalf("facetString(0) = %q", got)
	}
}
