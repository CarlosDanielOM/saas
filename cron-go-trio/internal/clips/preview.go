package clips

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type previews interface {
	UploadPreview(context.Context, string, string) (string, error)
	DeleteObjects(context.Context, []string) error
}

var channelPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
var idPattern = regexp.MustCompile(`^[a-fA-F0-9]{24}$`)

func prefix(rec bson.M) (string, error) {
	channel, id := doc.String(rec, "channelID"), shared.ObjectIDString(rec["_id"])
	if !channelPattern.MatchString(channel) {
		return "", errors.New("Invalid clip recommendation channelID")
	}
	if !idPattern.MatchString(id) {
		return "", errors.New("Invalid clip recommendation _id")
	}
	return "clip-recommendations/" + channel + "/" + id + "/", nil
}

func previewKeys(rec bson.M) ([]string, error) {
	scope, err := prefix(rec)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var keys []string
	for _, c := range doc.Array(rec, "candidates") {
		raw := doc.Get(c, "s3Key")
		key, ok := raw.(string)
		if raw == nil || ok && key == "" {
			// Upload may have succeeded before the key was stored.
			id := doc.Get(c, "_id")
			if id == nil {
				continue
			}
			candidateID := shared.ObjectIDString(id)
			if !idPattern.MatchString(candidateID) {
				return nil, errors.New("Invalid clip recommendation candidate _id")
			}
			key = scope + candidateID + ".mp4"
		}
		if !strings.HasPrefix(key, scope) || len(key) == len(scope) {
			return nil, errors.New("Clip recommendation preview key is outside the recommendation scope")
		}
		if !seen[key] {
			keys = append(keys, key)
			seen[key] = true
		}
	}
	return keys, nil
}
func (f *flow) deletePreviews(ctx context.Context) error {
	keys, err := previewKeys(f.rec)
	if err != nil || len(keys) == 0 {
		return err
	}
	if err = f.active(ctx); err != nil {
		return err
	}
	deleteCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err = f.objects.DeleteObjects(deleteCtx, keys); err != nil {
		return errors.New("Failed to delete clip recommendation previews")
	}
	return nil
}
func (f *flow) cleanup(ctx context.Context) error {
	if err := f.deletePreviews(ctx); err != nil {
		return err
	}
	return f.save(ctx, bson.M{"previewCleanupPending": false, "previewCleanupError": "", "previewCleanupNextRetryAt": nil})
}
