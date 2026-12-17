package clips

import (
	"context"
	"errors"
	"fmt"
	"regexp"
)

// PreviewCandidate is the subset of a candidate used for preview cleanup.
type PreviewCandidate struct {
	ID    string
	S3Key string
}

// PreviewRecord is the recommendation subset used for preview cleanup.
type PreviewRecord struct {
	ID         string
	ChannelID  string
	Candidates []PreviewCandidate
}

// PreviewRecordFromRecommendation extracts the cleanup fields from a record.
func PreviewRecordFromRecommendation(rec *Recommendation) PreviewRecord {
	if rec == nil {
		return PreviewRecord{}
	}
	candidates := make([]PreviewCandidate, 0, len(rec.Candidates))
	for _, candidate := range rec.Candidates {
		candidates = append(candidates, PreviewCandidate{ID: candidate.ID, S3Key: candidate.S3Key})
	}
	return PreviewRecord{ID: rec.ID, ChannelID: rec.ChannelID, Candidates: candidates}
}

// DeleteObjectsResult holds S3 DeleteObjects Errors entries.
type DeleteObjectsResult struct {
	Errors []any
}

// PreviewDeleteError matches the TS error thrown when S3 reports per-key
// deletion failures; Cause holds the reported errors.
type PreviewDeleteError struct {
	Cause any
}

func (e *PreviewDeleteError) Error() string {
	return "Failed to delete clip recommendation previews"
}

// Unwrap exposes a single error cause when applicable.
func (e *PreviewDeleteError) Unwrap() error {
	if err, ok := e.Cause.(error); ok {
		return err
	}
	return nil
}

// DeletePreviewKeysFunc performs one bounded DeleteObjects batch.
type DeletePreviewKeysFunc func(ctx context.Context, keys []string) (*DeleteObjectsResult, error)

var (
	clipChannelIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	clipObjectIDPattern  = regexp.MustCompile(`^[a-fA-F0-9]{24}$`)
)

// DeleteClipRecommendationPreviews ports deleteClipRecommendationPreviews. It
// validates the whole collection before deleting any batch and deletes only
// keys under the recommendation's own prefix.
func DeleteClipRecommendationPreviews(ctx context.Context, rec PreviewRecord, deleteKeys DeletePreviewKeysFunc) error {
	if !clipChannelIDPattern.MatchString(rec.ChannelID) {
		return errors.New("Invalid clip recommendation channelID")
	}
	if !clipObjectIDPattern.MatchString(rec.ID) {
		return errors.New("Invalid clip recommendation _id")
	}
	prefix := fmt.Sprintf("clip-recommendations/%s/%s/", rec.ChannelID, rec.ID)
	keySet := make(map[string]struct{})
	keys := make([]string, 0, len(rec.Candidates))
	for _, candidate := range rec.Candidates {
		key := candidate.S3Key
		if key == "" {
			if candidate.ID == "" {
				continue
			}
			if !clipObjectIDPattern.MatchString(candidate.ID) {
				return errors.New("Invalid clip recommendation candidate _id")
			}
			// Upload may have succeeded before its key was saved on the candidate.
			key = prefix + candidate.ID + ".mp4"
		}
		if !lenAtLeastPrefix(key, prefix) {
			return errors.New("Clip recommendation preview key is outside the recommendation scope")
		}
		if _, exists := keySet[key]; exists {
			continue
		}
		keySet[key] = struct{}{}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil
	}
	if deleteKeys == nil {
		return errors.New("Clip recommendation preview deletion is not configured")
	}
	ctx = ensureContext(ctx)
	for offset := 0; offset < len(keys); offset += 1000 {
		end := offset + 1000
		if end > len(keys) {
			end = len(keys)
		}
		result, err := deleteKeys(ctx, keys[offset:end])
		if err != nil {
			return err
		}
		if result != nil && len(result.Errors) > 0 {
			return &PreviewDeleteError{Cause: result.Errors}
		}
	}
	return nil
}

func lenAtLeastPrefix(key, prefix string) bool {
	return len(key) > len(prefix) && len(key) >= len(prefix) && key[:len(prefix)] == prefix
}
