package clips

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// CheckpointCache is the narrow Redis boundary used by clip checkpoints. Get
// returns "" when the key is absent.
type CheckpointCache interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
}

// ClipCheckpointKey builds clip-recommendations:v1:<id>:<sha256(body)>.
func ClipCheckpointKey(recommendationID, body string) string {
	sum := sha256.Sum256([]byte(body))
	return "clip-recommendations:v1:" + recommendationID + ":" + hex.EncodeToString(sum[:])
}

// Checkpoint ports clipCheckpoint. Only reuse a parsed result from the exact
// recommendation and request body; retries after hours must not re-query.
func Checkpoint[T any](
	ctx context.Context,
	cache CheckpointCache,
	recommendationID string,
	body string,
	run func() (T, error),
	assertActive func(context.Context) error,
) (T, error) {
	var zero T
	if recommendationID == "" {
		return run()
	}
	if cache == nil {
		return zero, errors.New("clip checkpoint cache is not configured")
	}
	ctx = ensureContext(ctx)
	key := ClipCheckpointKey(recommendationID, body)
	saved, err := cache.Get(ctx, key)
	if err != nil {
		return zero, err
	}
	if saved != "" {
		if assertActive != nil {
			if err := assertActive(ctx); err != nil {
				return zero, err
			}
		}
		var cached T
		if err := json.Unmarshal([]byte(saved), &cached); err != nil {
			return zero, err
		}
		return cached, nil
	}
	result, err := run()
	if err != nil {
		return zero, err
	}
	if assertActive != nil {
		if err := assertActive(ctx); err != nil {
			return zero, err
		}
	}
	encoded, err := MarshalJSONNoEscape(result)
	if err != nil {
		return zero, err
	}
	if err := cache.Set(ctx, key, string(encoded), ClipCheckpointTTL); err != nil {
		return zero, err
	}
	return result, nil
}
