package mediaoptimize

import (
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/media"
)

func bsonDValue(doc bson.D, key string) any {
	for _, element := range doc {
		if element.Key == key {
			return element.Value
		}
	}
	return nil
}

func TestQueueFiltersAndClaimFilter(t *testing.T) {
	now := time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC)
	backfill := queueFilter(QueueBackfill, now)
	if value, present := backfill["optimize"]; !present || value != nil {
		t.Fatalf("backfill filter = %#v", backfill)
	}
	exhausted := queueFilter(QueueExhausted, now)
	if exhausted["optimize.status"] != "running" || exhausted["optimize.attempts"].(bson.M)["$gte"] != maxAttempts {
		t.Fatalf("exhausted filter = %#v", exhausted)
	}
	if !exhausted["optimize.leaseUntil"].(bson.M)["$lte"].(time.Time).Equal(now) {
		t.Fatalf("exhausted lease = %#v", exhausted["optimize.leaseUntil"])
	}
	fresh := queueFilter(QueueFresh, now)
	clauses := fresh["$or"].(bson.A)
	if len(clauses) != 2 {
		t.Fatalf("fresh clauses = %#v", clauses)
	}
	pending := clauses[0].(bson.M)
	if pending["optimize.status"] != "pending" {
		t.Fatalf("pending clause = %#v", pending)
	}
	pendingAny := pending["$or"].(bson.A)
	if pendingAny[0].(bson.M)["optimize.nextAttemptAt"] != nil {
		t.Fatalf("pending null clause = %#v", pendingAny[0])
	}
	if !pendingAny[1].(bson.M)["optimize.nextAttemptAt"].(bson.M)["$lte"].(time.Time).Equal(now) {
		t.Fatalf("pending due clause = %#v", pendingAny[1])
	}
	running := clauses[1].(bson.M)
	if running["optimize.attempts"].(bson.M)["$lt"] != maxAttempts || running["optimize.status"] != "running" {
		t.Fatalf("running clause = %#v", running)
	}
	claim := claimFilter(QueueFresh, now)
	if value, present := claim["deletedAt"]; !present || value != nil {
		t.Fatalf("deletedAt filter = %#v", claim["deletedAt"])
	}
	if claim["scope"].(bson.M)["$ne"] != "system" {
		t.Fatalf("scope filter = %#v", claim["scope"])
	}
	regex := claim["s3Key"].(bson.M)["$not"].(bson.Regex)
	if regex.Pattern != `^library/thumbnails/` {
		t.Fatalf("thumbnail regex = %#v", regex)
	}
}

func TestClaimPipelineLeaseAndAttempts(t *testing.T) {
	now := time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		increment bool
		expected  int
	}{{true, 1}, {false, 0}} {
		pipeline := claimPipeline("token-1", now, tc.increment)
		if len(pipeline) != 1 {
			t.Fatalf("pipeline length = %d", len(pipeline))
		}
		setDoc := pipeline[0].(bson.D)
		optimize := bsonDValue(setDoc, "$set").(bson.D)
		mergeDoc := bsonDValue(optimize, "optimize").(bson.D)
		merged := bsonDValue(mergeDoc, "$mergeObjects").(bson.A)
		if len(merged) != 3 {
			t.Fatalf("merge objects = %#v", merged)
		}
		defaults := merged[0].(bson.D)
		if bsonDValue(defaults, "version") != media.MediaOptimizeVersion {
			t.Fatalf("defaults = %#v", defaults)
		}
		if len(bsonDValue(defaults, "pendingKeys").(bson.A)) != 0 || len(bsonDValue(defaults, "failedKinds").(bson.A)) != 0 {
			t.Fatalf("default arrays = %#v", defaults)
		}
		if merged[1] != "$optimize" {
			t.Fatalf("merge source = %#v", merged[1])
		}
		override := merged[2].(bson.D)
		if bsonDValue(override, "status") != "running" || bsonDValue(override, "claim") != "token-1" {
			t.Fatalf("override = %#v", override)
		}
		lease, ok := bsonDValue(override, "leaseUntil").(time.Time)
		if !ok || !lease.Equal(now.Add(jobLease)) {
			t.Fatalf("lease = %#v", bsonDValue(override, "leaseUntil"))
		}
		updated, ok := bsonDValue(override, "updatedAt").(time.Time)
		if !ok || !updated.Equal(now) {
			t.Fatalf("updatedAt = %#v", bsonDValue(override, "updatedAt"))
		}
		attempts := bsonDValue(override, "attempts").(bson.D)
		add := bsonDValue(attempts, "$add").(bson.A)
		if len(add) != 2 || add[1] != tc.expected {
			t.Fatalf("attempts add = %#v", add)
		}
		ifNull := add[0].(bson.D)
		args := bsonDValue(ifNull, "$ifNull").(bson.A)
		if len(args) != 2 || args[0] != "$optimize.attempts" || args[1] != 0 {
			t.Fatalf("ifNull = %#v", ifNull)
		}
	}
}

func TestDeletionSweepFilterProjectionAndRetries(t *testing.T) {
	now := time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC)
	filter := deletionSweepFilter(now)
	if filter["deletedAt"].(bson.M)["$type"] != "date" {
		t.Fatalf("deletedAt filter = %#v", filter["deletedAt"])
	}
	requested := filter["deletion.requestedAt"].(bson.M)
	if requested["$type"] != "date" || !requested["$lte"].(time.Time).Equal(now.Add(-10*time.Minute)) {
		t.Fatalf("requestedAt filter = %#v", requested)
	}
	nor := filter["$nor"].(bson.A)
	if len(nor) != 2 || nor[0].(bson.M)["deletion"].(bson.M)["$type"] != "array" ||
		nor[1].(bson.M)["deletion.requestedAt"].(bson.M)["$type"] != "array" {
		t.Fatalf("$nor = %#v", nor)
	}
	due := filter["$or"].(bson.A)
	if len(due) != 2 || due[0].(bson.M)["deletion.nextAttemptAt"] != nil {
		t.Fatalf("due filter = %#v", due)
	}
	if !due[1].(bson.M)["deletion.nextAttemptAt"].(bson.M)["$lte"].(time.Time).Equal(now) {
		t.Fatalf("due lte = %#v", due[1])
	}
	projection := deletionProjection()
	for _, key := range []string{"deletion", "optimize.pendingKeys", "variants.s3Key", "s3Key", "scope", "thumbnailAssetID"} {
		if projection[key] != 1 {
			t.Fatalf("projection missing %s: %#v", key, projection)
		}
	}
	for input, expected := range map[any]int{
		nil: 0, -1: 0, 0: 0, 5: 5, int64(12): 12, float64(3): 3, float64(3.5): 0, "7": 0, float64(-2): 0, 9007199254740992.0: 0,
	} {
		if got := deletionAttempts(input); got != expected {
			t.Fatalf("deletionAttempts(%v) = %d, want %d", input, got, expected)
		}
	}
	if deletionRetryDelay(0) != 5*time.Minute || deletionRetryDelay(1) != 10*time.Minute ||
		deletionRetryDelay(6) != 320*time.Minute || deletionRetryDelay(7) != 6*time.Hour ||
		deletionRetryDelay(12) != 6*time.Hour {
		t.Fatalf("retry delays wrong")
	}
}

func TestDeletionKeysDefensiveAndOrdered(t *testing.T) {
	nonArrays := bson.M{
		"s3Key":    "original.mp4",
		"deletion": bson.M{"keys": "not-an-array"},
		"variants": bson.M{"s3Key": "not-an-array"},
		"optimize": bson.M{"pendingKeys": "not-an-array"},
	}
	if got := deletionKeys(nonArrays); len(got) != 1 || got[0] != "original.mp4" {
		t.Fatalf("non-array keys = %#v", got)
	}
	badEntries := bson.M{
		"s3Key":    "second.mp4",
		"deletion": bson.M{"keys": bson.A{nil, 44, "", "recorded"}},
		"variants": bson.A{nil, false, bson.M{"s3Key": ""}, bson.M{"s3Key": bson.A{"wrong-type"}}, bson.M{"s3Key": "copy"}},
		"optimize": bson.M{"pendingKeys": bson.A{"copy", "", bson.M{}, "pending"}},
	}
	got := deletionKeys(badEntries)
	want := []string{"second.mp4", "recorded", "copy", "pending", "copy"}
	if len(got) != len(want) {
		t.Fatalf("bad entry keys = %#v", got)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("bad entry keys = %#v, want %#v", got, want)
		}
	}
}

func TestDeletionRecordValidation(t *testing.T) {
	now := time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC)
	if at, ok := deletionRecord(bson.M{"deletion": bson.M{"requestedAt": now}}); !ok || !at.Equal(now) {
		t.Fatalf("valid record = %s, %v", at, ok)
	}
	if at, ok := deletionRecord(bson.M{"deletion": bson.M{"requestedAt": bson.DateTime(now.UnixMilli())}}); !ok || !at.Equal(now) {
		t.Fatalf("bson date record = %s, %v", at, ok)
	}
	for _, row := range []bson.M{
		{},
		{"deletion": "bad"},
		{"deletion": bson.A{bson.M{"requestedAt": now}}},
		{"deletion": bson.M{"requestedAt": bson.A{now}}},
		{"deletion": bson.M{"requestedAt": "2026-12-04"}},
	} {
		if _, ok := deletionRecord(row); ok {
			t.Fatalf("record %#v should be malformed", row)
		}
	}
}

func TestDecodeClaimedRowAndUTF8(t *testing.T) {
	id, err := bson.ObjectIDFromHex("0123456789abcdef01234567")
	if err != nil {
		t.Fatalf("ObjectIDFromHex: %v", err)
	}
	now := time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC)
	next := now.Add(10 * time.Minute)
	row := bson.M{
		"_id":          id,
		"s3Key":        "私の動画🎬/original.mp4",
		"originalName": "",
		"fileName":     "動画 🎬.mp4",
		"mimeType":     "video/mp4",
		"mediaType":    "video",
		"bytes":        42.0,
		"optimize": bson.M{
			"status":        "running",
			"version":       1,
			"reasons":       bson.A{"fps", 7, "bitrate"},
			"attempts":      2,
			"nextAttemptAt": next,
			"claim":         "old-claim",
			"leaseUntil":    nil,
			"pendingKeys":   bson.A{"old-key", "", 5},
			"failedKinds":   bson.A{"vp9", false, "hevc"},
			"lastError":     nil,
			"updatedAt":     now,
		},
	}
	claimed, err := claimedMediaFromRow(row, "new-token")
	if err != nil {
		t.Fatalf("claimedMediaFromRow: %v", err)
	}
	if claimed.ID != id.Hex() || claimed.Claim != "new-token" || claimed.S3Key != "私の動画🎬/original.mp4" ||
		claimed.FileName != "動画 🎬.mp4" || claimed.MimeType != "video/mp4" || claimed.MediaType != "video" ||
		claimed.Bytes != 42 {
		t.Fatalf("claimed = %#v", claimed)
	}
	optimize := claimed.Optimize
	if optimize.Status != "running" || optimize.Version != 1 || optimize.Attempts != 2 || optimize.UpdatedAt != now {
		t.Fatalf("optimize = %#v", optimize)
	}
	if len(optimize.Reasons) != 2 || optimize.Reasons[0] != "fps" || optimize.Reasons[1] != "bitrate" {
		t.Fatalf("reasons = %#v", optimize.Reasons)
	}
	if optimize.NextAttemptAt == nil || !optimize.NextAttemptAt.Equal(next) || optimize.LeaseUntil != nil || optimize.LastError != nil {
		t.Fatalf("nullable fields = %#v", optimize)
	}
	if len(optimize.PendingKeys) != 2 || optimize.PendingKeys[0] != "old-key" || optimize.PendingKeys[1] != "" {
		t.Fatalf("pendingKeys = %#v", optimize.PendingKeys)
	}
	if len(optimize.FailedKinds) != 2 || optimize.FailedKinds[0] != media.VariantVP9 || optimize.FailedKinds[1] != media.VariantHEVC {
		t.Fatalf("failedKinds = %#v", optimize.FailedKinds)
	}
	if _, err := claimedMediaFromRow(bson.M{"_id": id}, "token"); err == nil {
		t.Fatal("missing optimize must fail")
	}
	if _, err := claimedMediaFromRow(bson.M{"optimize": bson.M{}}, "token"); err == nil {
		t.Fatal("missing ObjectID must fail")
	}
	if doc.ObjectIDHex("abc") != "abc" || doc.ObjectIDHex(nil) != "" {
		t.Fatal("objectIDHex fallback")
	}
}

func TestOwnershipFilterAndOptimizeDocument(t *testing.T) {
	if _, err := ownershipFilter(nil, time.Now()); err == nil {
		t.Fatal("nil job must fail")
	}
	if _, err := ownershipFilter(&ClaimedMedia{ID: "not-an-id"}, time.Now()); err == nil {
		t.Fatal("invalid ObjectID must fail")
	}
	now := time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC)
	filter, err := ownershipFilter(&ClaimedMedia{ID: "0123456789abcdef01234567", S3Key: "files/original.mp4", Claim: "claim-1"}, now)
	if err != nil {
		t.Fatalf("ownershipFilter: %v", err)
	}
	if filter["s3Key"] != "files/original.mp4" || filter["optimize.claim"] != "claim-1" ||
		filter["optimize.status"] != "running" || filter["deletedAt"] != nil {
		t.Fatalf("ownership filter = %#v", filter)
	}
	if !filter["optimize.leaseUntil"].(bson.M)["$gt"].(time.Time).Equal(now) {
		t.Fatalf("ownership lease = %#v", filter["optimize.leaseUntil"])
	}
	if _, ok := filter["_id"].(bson.ObjectID); !ok {
		t.Fatalf("ownership id = %#v", filter["_id"])
	}

	next := now.Add(time.Hour)
	lastError := "失败 🎬"
	doc := optimizeDocument(FinishedState{
		Status:        "pending",
		Version:       media.MediaOptimizeVersion,
		Reasons:       nil,
		Attempts:      2,
		NextAttemptAt: &next,
		PendingKeys:   nil,
		FailedKinds:   nil,
		LastError:     &lastError,
		UpdatedAt:     now,
	})
	if bsonDValue(doc, "status") != "pending" || bsonDValue(doc, "attempts") != 2 ||
		bsonDValue(doc, "version") != media.MediaOptimizeVersion || bsonDValue(doc, "lastError") != lastError {
		t.Fatalf("optimize doc = %#v", doc)
	}
	if value, ok := bsonDValue(doc, "nextAttemptAt").(time.Time); !ok || !value.Equal(next) {
		t.Fatalf("nextAttemptAt = %#v", bsonDValue(doc, "nextAttemptAt"))
	}
	if len(bsonDValue(doc, "reasons").([]string)) != 0 || len(bsonDValue(doc, "pendingKeys").([]string)) != 0 ||
		len(bsonDValue(doc, "failedKinds").([]media.VariantKind)) != 0 {
		t.Fatalf("empty slices = %#v", doc)
	}
	if bsonDValue(doc, "claim") != nil || bsonDValue(doc, "leaseUntil") != nil {
		t.Fatalf("claim fields = %#v", doc)
	}
	plain := optimizeDocument(FinishedState{Status: "failed", UpdatedAt: now})
	if bsonDValue(plain, "nextAttemptAt") != nil || bsonDValue(plain, "lastError") != nil {
		t.Fatalf("nil fields = %#v", plain)
	}
	if !strings.Contains(lastError, "🎬") {
		t.Fatal("fixture text changed")
	}
}
