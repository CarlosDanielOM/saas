package clips

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const previewRecommendationID = "0123456789abcdef01234567"
const previewCandidateID = "abcdef0123456789abcdef01"
const previewPrefix = "clip-recommendations/channel-123/" + previewRecommendationID + "/"

func previewFixture(candidates ...PreviewCandidate) PreviewRecord {
	return PreviewRecord{ID: previewRecommendationID, ChannelID: "channel-123", Candidates: candidates}
}

func TestDeletePreviewsValidatesAndBatchesDeduplicates(t *testing.T) {
	rec := previewFixture(
		PreviewCandidate{S3Key: previewPrefix + "first.mp4"},
		PreviewCandidate{S3Key: previewPrefix + "second.mp4"},
		PreviewCandidate{S3Key: previewPrefix + "first.mp4"},
	)
	var batches [][]string
	if err := DeleteClipRecommendationPreviews(context.Background(), rec, func(ctx context.Context, keys []string) (*DeleteObjectsResult, error) {
		batches = append(batches, append([]string(nil), keys...))
		return &DeleteObjectsResult{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || len(batches[0]) != 2 || batches[0][0] != previewPrefix+"first.mp4" || batches[0][1] != previewPrefix+"second.mp4" {
		t.Fatalf("batches = %#v", batches)
	}

	for _, rec := range []PreviewRecord{
		previewFixture(PreviewCandidate{ID: previewCandidateID}),
		previewFixture(PreviewCandidate{ID: previewCandidateID, S3Key: ""}),
	} {
		var keys []string
		if err := DeleteClipRecommendationPreviews(context.Background(), rec, func(ctx context.Context, batch []string) (*DeleteObjectsResult, error) {
			keys = append(keys, batch...)
			return &DeleteObjectsResult{}, nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(keys) != 1 || keys[0] != previewPrefix+previewCandidateID+".mp4" {
			t.Fatalf("reconstructed keys = %#v", keys)
		}
	}

	for _, ids := range [][2]string{{previewRecommendationID, previewCandidateID}, {strings.ToUpper(previewRecommendationID), strings.ToUpper(previewCandidateID)}} {
		rec := previewFixture(PreviewCandidate{ID: ids[1]})
		rec.ID = ids[0]
		var key string
		if err := DeleteClipRecommendationPreviews(context.Background(), rec, func(ctx context.Context, batch []string) (*DeleteObjectsResult, error) {
			key = batch[0]
			return &DeleteObjectsResult{}, nil
		}); err != nil {
			t.Fatal(err)
		}
		if key != "clip-recommendations/channel-123/"+ids[0]+"/"+ids[1]+".mp4" {
			t.Fatalf("serialized id key = %q", key)
		}
	}

	keys := make([]PreviewCandidate, 0, 2001)
	for i := 0; i < 2001; i++ {
		keys = append(keys, PreviewCandidate{S3Key: previewPrefix + "k" + itoaForTest(i) + ".mp4"})
	}
	var batchSizes []int
	if err := DeleteClipRecommendationPreviews(context.Background(), previewFixture(keys...), func(ctx context.Context, batch []string) (*DeleteObjectsResult, error) {
		batchSizes = append(batchSizes, len(batch))
		return &DeleteObjectsResult{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(batchSizes) != 3 || batchSizes[0] != 1000 || batchSizes[1] != 1000 || batchSizes[2] != 1 {
		t.Fatalf("batch sizes = %#v", batchSizes)
	}
}

func TestDeletePreviewsRejectsInvalidScopeAndPropagatesErrors(t *testing.T) {
	invalidKeys := []string{
		"clip-recommendations/other-channel/" + previewRecommendationID + "/preview.mp4",
		"clip-recommendations/channel-123/" + previewCandidateID + "/preview.mp4",
		strings.TrimSuffix(previewPrefix, "/") + "-other/preview.mp4",
		strings.TrimSuffix(previewPrefix, "/"),
		" ",
		"",
	}
	for _, key := range invalidKeys {
		rec := previewFixture(PreviewCandidate{S3Key: key})
		calls := 0
		err := DeleteClipRecommendationPreviews(context.Background(), rec, func(ctx context.Context, batch []string) (*DeleteObjectsResult, error) {
			calls++
			return &DeleteObjectsResult{}, nil
		})
		if key == "" {
			// Empty without a candidate ID is a no-op, matching schema defaults without an id.
			if err != nil || calls != 0 {
				t.Fatalf("empty key err=%v calls=%d", err, calls)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "outside the recommendation scope") || calls != 0 {
			t.Fatalf("key %q err=%v calls=%d", key, err, calls)
		}
	}

	for _, channelID := range []string{"", " ", "/", "..", "channel/other", "channel\\other", "channel\n"} {
		rec := previewFixture(PreviewCandidate{S3Key: previewPrefix + "preview.mp4"})
		rec.ChannelID = channelID
		if err := DeleteClipRecommendationPreviews(context.Background(), rec, func(ctx context.Context, batch []string) (*DeleteObjectsResult, error) {
			t.Fatal("must not delete")
			return nil, nil
		}); err == nil || !strings.Contains(err.Error(), "Invalid clip recommendation channelID") {
			t.Fatalf("channel %q error = %v", channelID, err)
		}
	}
	for _, id := range []string{"", " ", "..", "other/path", strings.Repeat("a", 23), strings.Repeat("g", 24)} {
		rec := previewFixture(PreviewCandidate{S3Key: previewPrefix + "preview.mp4"})
		rec.ID = id
		if err := DeleteClipRecommendationPreviews(context.Background(), rec, func(ctx context.Context, batch []string) (*DeleteObjectsResult, error) {
			t.Fatal("must not delete")
			return nil, nil
		}); err == nil || !strings.Contains(err.Error(), "Invalid clip recommendation _id") {
			t.Fatalf("recommendation id %q error = %v", id, err)
		}
	}
	for _, id := range []string{" ", "..", "other/path", strings.Repeat("a", 23), strings.Repeat("g", 24)} {
		rec := previewFixture(PreviewCandidate{S3Key: previewPrefix + "preview.mp4"}, PreviewCandidate{ID: id})
		if err := DeleteClipRecommendationPreviews(context.Background(), rec, func(ctx context.Context, batch []string) (*DeleteObjectsResult, error) {
			t.Fatal("must not delete")
			return nil, nil
		}); err == nil || !strings.Contains(err.Error(), "Invalid clip recommendation candidate _id") {
			t.Fatalf("candidate id %q error = %v", id, err)
		}
	}
	if err := DeleteClipRecommendationPreviews(context.Background(), previewFixture(PreviewCandidate{}), nil); err != nil {
		t.Fatalf("candidate without key or id should be no-op: %v", err)
	}

	// Reported S3 errors throw with details and stop later batches.
	keys := make([]PreviewCandidate, 0, 1001)
	for i := 0; i < 1001; i++ {
		keys = append(keys, PreviewCandidate{S3Key: previewPrefix + "k" + itoaForTest(i) + ".mp4"})
	}
	calls := 0
	err := DeleteClipRecommendationPreviews(context.Background(), previewFixture(keys...), func(ctx context.Context, batch []string) (*DeleteObjectsResult, error) {
		calls++
		return &DeleteObjectsResult{Errors: []any{map[string]any{"Code": "AccessDenied"}}}, nil
	})
	var deleteErr *PreviewDeleteError
	if !errors.As(err, &deleteErr) || !strings.Contains(err.Error(), "Failed to delete") || calls != 1 || deleteErr.Cause == nil {
		t.Fatalf("reported error = %v calls=%d", err, calls)
	}
	failure := errors.New("Delete request failed")
	if err := DeleteClipRecommendationPreviews(context.Background(), previewFixture(PreviewCandidate{S3Key: previewPrefix + "preview.mp4"}), func(ctx context.Context, batch []string) (*DeleteObjectsResult, error) {
		return nil, failure
	}); err != failure {
		t.Fatalf("propagated error = %v", err)
	}
	if err := DeleteClipRecommendationPreviews(context.Background(), previewFixture(), nil); err != nil {
		t.Fatalf("empty candidates should be no-op: %v", err)
	}
}

func itoaForTest(value int) string {
	if value == 0 {
		return "0"
	}
	digits := make([]byte, 0, 8)
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	return string(digits)
}
