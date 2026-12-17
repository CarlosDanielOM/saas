package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("media-optimize", mediaOptimize) }

// Called only from the isolated runner. A seekable output gives a real late
// moov atom. Seven seconds also exceeds the VOD scout's five-second minimum.
func mediaMP4(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	f, err := os.CreateTemp("", "lab-video-*.mp4")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	if err := f.Close(); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-loglevel", "error", "-y", "-filter_threads", "1",
		"-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10:duration=7",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=7", "-c:v", "libx264", "-threads", "1",
		"-preset", "ultrafast", "-crf", "28", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", f.Name())
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("synthetic MP4 generation: %w", err)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		return nil, err
	}
	if bytes.Index(data, []byte("mdat")) < 0 || bytes.Index(data, []byte("moov")) <= bytes.Index(data, []byte("mdat")) {
		return nil, fmt.Errorf("expected a late-index fixture")
	}
	return data, nil
}

const mediaAssets = "mediaassets"
const mediaObject = "fixture/mañana猫.mp4"

type mediaStorage struct {
	mu               sync.Mutex
	suite            *lab.Suite
	data, put        []byte
	key              string
	missing, invalid bool
	gets, puts       int
}

func (f *mediaStorage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reject := func() { f.invalid = true; w.WriteHeader(400) }
	key := strings.TrimPrefix(r.URL.Path, "/fixtures/")
	if key == r.URL.Path || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
		reject()
		return
	}
	running := bson.M{"s3Key": mediaObject, "optimize.status": "running", "optimize.claim": bson.M{"$type": "string", "$ne": ""},
		"optimize.leaseUntil": bson.M{"$gt": time.Now()}}
	switch r.Method {
	case "GET":
		f.gets++
		if key != mediaObject || mediaCount(r.Context(), f.suite, mediaAssets, running, 1) != nil {
			reject()
			return
		}
		if f.missing {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(f.data)))
		w.Write(f.data)
	case "PUT":
		f.puts++
		running["optimize.pendingKeys"] = bson.A{key}
		if ok, _ := regexp.MatchString(`^fixture/opt/[a-f0-9]{16}-h264\.mp4$`, key); !ok ||
			mediaCount(r.Context(), f.suite, mediaAssets, running, 1) != nil || r.Header.Get("Content-Type") != "video/mp4" ||
			r.Header.Get("x-amz-acl") != "public-read" || r.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
			reject()
			return
		}
		var payload io.Reader = r.Body
		if strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") {
			payload = httputil.NewChunkedReader(payload)
		}
		body, err := io.ReadAll(io.LimitReader(payload, 2<<20))
		if err != nil || len(body) < 12 || string(body[4:8]) != "ftyp" {
			reject()
			return
		}
		f.key, f.put = key, body
		w.Header().Set("ETag", `"lab"`)
		w.WriteHeader(200)
	default:
		reject()
	}
}

func mediaOptimize(ctx context.Context, s *lab.Suite) error {
	now := time.Now().UTC().Truncate(time.Millisecond)
	asset := func(key string, age int) bson.M {
		return bson.M{"_id": bson.NewObjectID(), "s3Key": key, "scope": "private", "bucket": "fixtures", "bytes": 123,
			"originalName": "sonido.mp3", "fileName": "sonido.mp3", "mimeType": "audio/mpeg", "mediaType": "audio", "ownerChannelID": "7921",
			"createdAt": now.Add(-time.Duration(age) * time.Minute), "deletedAt": nil}
	}
	fresh := asset("fixture/ready.mp3", 1)
	fresh["optimize"] = bson.M{"status": "pending", "attempts": 0, "version": 1, "updatedAt": now, "pendingKeys": bson.A{}}
	system := asset("fixture/system.mp3", 0)
	system["scope"] = "system"
	system["optimize"] = fresh["optimize"]
	live := asset("fixture/leased.mp3", 0)
	live["optimize"] = bson.M{"status": "running", "claim": "other", "attempts": 1, "leaseUntil": now.Add(time.Hour)}
	coll := s.DB.Collection(mediaAssets)
	if _, err := coll.InsertMany(ctx, []any{fresh, system, live, asset("fixture/a.mp3", 2), asset("fixture/b.mp3", 3)}); err != nil {
		return err
	}
	vars := map[string]string{"S3_BUCKET": "fixtures", "S3_ENDPOINT_URL": "http://127.0.0.1:19000", "S3_REGION": "test",
		"S3_ACCESS_KEY": "fixture", "S3_SECRET_KEY": "fixture", "MEDIA_OPTIMIZE_BACKFILL_LIMIT": "1"}
	if err := s.Once(ctx, vars); err != nil {
		return err
	}
	if err := mediaCount(ctx, s, mediaAssets, bson.M{"_id": fresh["_id"], "optimize.status": "skipped", "optimize.reasons": bson.A{"audio"},
		"optimize.attempts": 1, "optimize.updatedAt": bson.M{"$type": "date"}}, 1); err != nil {
		return err
	}
	if err := mediaCount(ctx, s, mediaAssets, bson.M{"optimize": nil}, 2); err != nil {
		return err
	}

	data, err := mediaMP4(ctx)
	if err != nil {
		return err
	}
	video := asset(mediaObject, 0)
	video["originalName"], video["fileName"], video["mediaType"], video["mimeType"], video["bytes"] = "mañana猫.mp4", "mañana猫.mp4", "video", "video/mp4", len(data)
	video["optimize"] = fresh["optimize"]
	if _, err := coll.InsertOne(ctx, video); err != nil {
		return err
	}
	missing := &mediaStorage{suite: s, missing: true}
	before := time.Now().Add(10*time.Minute - time.Second)
	err = s.Injected(ctx, vars, missing)
	if !errors.Is(err, core.ErrPassFailed) || missing.invalid || missing.gets != 1 || missing.puts != 0 {
		return fmt.Errorf("missing object did not fail a single claimed pass")
	}
	retry := bson.M{"_id": video["_id"], "optimize.status": "pending", "optimize.attempts": 1, "optimize.claim": nil, "optimize.leaseUntil": nil,
		"optimize.nextAttemptAt": bson.M{"$gte": before, "$lte": time.Now().Add(10*time.Minute + time.Second)}}
	if err := mediaCount(ctx, s, mediaAssets, retry, 1); err != nil {
		return err
	}
	// A deferred retry cannot block backfill. Its cap must survive restarts.
	for range 2 {
		if err := s.Injected(ctx, vars, nil); err != nil {
			return err
		}
	}
	if err := mediaCount(ctx, s, "media_optimize_worker_state", bson.M{"_id": "backfill", "used": 1}, 1); err != nil {
		return err
	}
	if err := mediaCount(ctx, s, mediaAssets, bson.M{"s3Key": "fixture/a.mp3", "optimize.status": "skipped"}, 1); err != nil {
		return err
	}
	if err := mediaCount(ctx, s, mediaAssets, bson.M{"s3Key": "fixture/b.mp3", "optimize": nil}, 1); err != nil {
		return err
	}
	if _, err := coll.UpdateOne(ctx, retry, bson.M{"$set": bson.M{"optimize.nextAttemptAt": now.Add(-time.Minute)}}); err != nil {
		return err
	}
	store := &mediaStorage{suite: s, data: data}
	if err := s.Injected(ctx, vars, store); err != nil {
		return err
	}
	moov := bytes.Index(store.put, []byte("moov"))
	if store.invalid || store.gets != 1 || store.puts != 1 || moov < 0 || moov >= bytes.Index(store.put, []byte("mdat")) {
		return fmt.Errorf("missing tracked faststart H.264 upload")
	}
	published := bson.M{"_id": video["_id"], "s3Key": mediaObject, "probe.vcodec": "h264", "probe.moovAtEnd": true, "probe.probedAt": bson.M{"$type": "date"},
		"optimize.status": "done", "optimize.attempts": 2, "optimize.pendingKeys": bson.A{}, "optimize.failedKinds": bson.A{}, "optimize.reasons": bson.A{"index"},
		"optimize.claim": nil, "optimize.leaseUntil": nil, "optimize.nextAttemptAt": nil,
		"variants": bson.M{"$size": 1}, "variants.0.kind": "h264", "variants.0.remux": true, "variants.0.s3Key": store.key,
		"variants.0.bytes": len(store.put), "variants.0.mimeType": "video/mp4", "variants.0.version": 1, "variants.0.createdAt": bson.M{"$type": "date"}}
	if err := mediaCount(ctx, s, mediaAssets, published, 1); err != nil {
		return err
	}
	if err := s.Injected(ctx, vars, nil); err != nil {
		return err
	}
	if err := mediaCount(ctx, s, mediaAssets, bson.M{"_id": system["_id"], "optimize.status": "pending", "optimize.attempts": 0}, 1); err != nil {
		return err
	}
	if err := mediaCount(ctx, s, mediaAssets, bson.M{"_id": live["_id"], "optimize.claim": "other", "optimize.attempts": 1}, 1); err != nil {
		return err
	}
	return mediaCount(ctx, s, mediaAssets, published, 1)
}
