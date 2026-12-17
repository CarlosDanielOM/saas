package mediaoptimize

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type deletionFixture struct {
	rows              []bson.M
	thumb             bson.M
	shared, failRetry bool
	removed           []bson.M
	retries           []bson.M
}

func (d *deletionFixture) tombstones(context.Context, time.Time) ([]bson.M, error) {
	return d.rows, nil
}
func (d *deletionFixture) find(_ context.Context, filter, _ bson.M) (bson.M, error) {
	if _, ok := filter["thumbnailAssetID"]; ok {
		if d.shared {
			return bson.M{"_id": bson.NewObjectID()}, nil
		}
		return nil, nil
	}
	if filter["scope"] == "system" && filter["_id"] == d.thumb["_id"] {
		return d.thumb, nil
	}
	return nil, nil
}
func (d *deletionFixture) remove(_ context.Context, filter bson.M) error {
	d.removed = append(d.removed, filter)
	return nil
}
func (d *deletionFixture) reschedule(_ context.Context, filter, set bson.M) error {
	if d.failRetry {
		return errors.New("write failed")
	}
	d.retries = append(d.retries, bson.M{"filter": filter, "set": set})
	return nil
}
func tombstone(now time.Time, key string) bson.M {
	return bson.M{"_id": bson.NewObjectID(), "deletedAt": now, "scope": "private", "s3Key": key, "deletion": bson.M{"requestedAt": bson.NewDateTimeFromTime(now.Add(-11 * time.Minute))}}
}
func TestSharedThumbnailAndLegacySnapshot(t *testing.T) {
	f := setup(t)
	now := f.clock.Now()
	parent, thumb := tombstone(now, "original"), tombstone(now, "thumb")
	thumb["scope"] = "system"
	thumb["variants"] = bson.A{bson.M{"s3Key": "copy"}}
	parent["thumbnailAssetID"] = thumb["_id"]
	parent["deletion"].(bson.M)["keys"] = bson.A{"thumb", "copy"}
	d := &deletionFixture{rows: []bson.M{parent, thumb}, thumb: thumb, shared: true}
	f.objects = map[string]bool{"original": true, "thumb": true, "copy": true}
	result, err := f.w.sweepDeletions(t.Context(), d, now)
	if err != nil || result.Failed || result.Events != 2 || len(d.removed) != 1 || len(d.retries) != 1 || !f.objects["thumb"] || !f.objects["copy"] || f.objects["original"] {
		t.Fatal(result, err, d, f.objects)
	}
	if d.removed[0]["deletion.requestedAt"] != doc.Get(parent, "deletion.requestedAt") || d.removed[0]["_id"] != parent["_id"] {
		t.Fatal(d.removed)
	}
	retry := doc.Map(d.retries[0], "set")
	if retry["deletion.nextAttemptAt"] != now.Add(5*time.Minute) || retry["deletion.attempts"] != int32(1) {
		t.Fatal(retry)
	}
	d.rows = []bson.M{thumb}
	d.shared = false
	result, err = f.w.sweepDeletions(t.Context(), d, now.Add(5*time.Minute))
	if err != nil || result.Failed || result.Events != 1 || len(f.objects) != 0 || len(d.removed) != 2 {
		t.Fatal(err, result, d, f.objects)
	}
}
func TestThumbnailCleanupRetriesAndDeletionOrder(t *testing.T) {
	f := setup(t)
	now := f.clock.Now()
	parent, thumb := tombstone(now, "original"), tombstone(now, "thumb")
	thumb["scope"] = "system"
	parent["thumbnailAssetID"] = thumb["_id"]
	parent["deletion"].(bson.M)["attempts"] = 12
	d := &deletionFixture{rows: []bson.M{parent}, thumb: thumb}
	f.failDelete = true
	result, err := f.w.sweepDeletions(t.Context(), d, now)
	if err != nil || !result.Failed || len(d.removed) != 0 || len(d.retries) != 1 || doc.Map(d.retries[0], "set")["deletion.nextAttemptAt"] != now.Add(6*time.Hour) {
		t.Fatal(err, result, d)
	}
	f.failDelete = false
	result, err = f.w.sweepDeletions(t.Context(), d, now.Add(6*time.Hour))
	if err != nil || result.Failed || len(d.removed) != 2 || d.removed[0]["_id"] != thumb["_id"] || d.removed[1]["_id"] != parent["_id"] {
		t.Fatal(err, result, d)
	}
}
func TestMalformedDeletionsAndBackoffFailure(t *testing.T) {
	f := setup(t)
	now := f.clock.Now()
	filter := deletionFilter(now)
	if len(doc.Array(filter, "$nor")) != 2 || doc.Get(filter["deletion.requestedAt"], "$lte") != now.Add(-10*time.Minute) {
		t.Fatal(filter)
	}
	bad := tombstone(now, "bad")
	bad["deletion"] = bson.A{bad["deletion"]}
	protected := tombstone(now, "protected")
	protected["scope"] = "system"
	good := tombstone(now, "good")
	good["deletion"].(bson.M)["keys"] = bson.A{nil, 44, "", "copy"}
	good["optimize"] = bson.M{"pendingKeys": "not-an-array"}
	good["variants"] = bson.A{nil, false, bson.M{"s3Key": bson.A{"bad"}}, bson.M{"s3Key": "variant"}}
	if got := deletionKeys(good); !slices.Equal(got, []string{"good", "copy", "variant"}) {
		t.Fatal(got)
	}
	d := &deletionFixture{rows: []bson.M{bad, protected, good}, shared: true, failRetry: true}
	result, err := f.w.sweepDeletions(t.Context(), d, now)
	if err != nil || !result.Failed || result.Events != 2 || len(d.removed) != 1 || d.removed[0]["_id"] != good["_id"] {
		t.Fatal(err, result, d)
	}
}
