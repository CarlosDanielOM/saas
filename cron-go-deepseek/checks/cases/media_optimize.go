package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

const (
	mediaOptDryRunText = "media-optimize: check host pressure, then optimize at most one asset per pass"
	mediaOptBucket     = "fixtures-bucket"
	mediaOptAssets     = "mediaassets"
	mediaOptState      = "media_optimize_worker_state"
)

var mediaOptVariantKeyRE = regexp.MustCompile(`^(.+/)?opt/[0-9a-f]{16}-(h264|hevc|vp9|webp)\.(mp4|webm|webp)$`)

func init() {
	lab.Register("media-optimize", mediaOptimizeCase)
}

func mediaOptimizeCase(ctx context.Context, s *lab.Suite) error {
	return mediaRunCase(ctx, s, mediaOptimizeBody)
}

type mediaS3Fake struct {
	server *httptest.Server
	mu     sync.Mutex

	objects          map[string][]byte
	requests         []string
	deletes          []string
	putHeaders       map[string]http.Header
	violations       []string
	getFailPrefix    string
	putFailPrefix    string
	deleteFailPrefix string
	onPut            func(key string) error
}

func mediaNewS3Fake() *mediaS3Fake {
	fake := &mediaS3Fake{
		objects:    map[string][]byte{},
		putHeaders: map[string]http.Header{},
	}
	fake.server = httptest.NewServer(fake)
	return fake
}

func (f *mediaS3Fake) close() {
	if f != nil {
		sharedCloseServer(f.server)
	}
}

func (f *mediaS3Fake) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects = map[string][]byte{}
	f.requests = nil
	f.deletes = nil
	f.putHeaders = map[string]http.Header{}
	f.violations = nil
	f.getFailPrefix = ""
	f.putFailPrefix = ""
	f.deleteFailPrefix = ""
	f.onPut = nil
}

func (f *mediaS3Fake) putObject(key string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[key] = append([]byte(nil), data...)
}

func (f *mediaS3Fake) setPutFailPrefix(prefix string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putFailPrefix = prefix
}

func (f *mediaS3Fake) setDeleteFailPrefix(prefix string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteFailPrefix = prefix
}

func (f *mediaS3Fake) setOnPut(fn func(key string) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onPut = fn
}

func (f *mediaS3Fake) object(key string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.objects[key]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), data...), true
}

func (f *mediaS3Fake) objectKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := make([]string, 0, len(f.objects))
	for key := range f.objects {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (f *mediaS3Fake) requestList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *mediaS3Fake) deleteList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deletes...)
}

func (f *mediaS3Fake) headers(key string) http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	header := f.putHeaders[key]
	if header == nil {
		return nil
	}
	return header.Clone()
}

func (f *mediaS3Fake) violationList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.violations...)
}

func (f *mediaS3Fake) addViolation(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.violations = append(f.violations, fmt.Sprintf(format, args...))
}

func (f *mediaS3Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	prefix := "/" + mediaOptBucket + "/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, prefix)
	switch r.Method {
	case http.MethodGet:
		f.mu.Lock()
		f.requests = append(f.requests, "GET "+key)
		fail := f.getFailPrefix != "" && strings.HasPrefix(key, f.getFailPrefix)
		data, ok := f.objects[key]
		f.mu.Unlock()
		if fail {
			http.Error(w, "fixture get failure", http.StatusInternalServerError)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case http.MethodPut:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "fixture read failure", http.StatusInternalServerError)
			return
		}
		f.mu.Lock()
		onPut := f.onPut
		fail := f.putFailPrefix != "" && strings.HasPrefix(key, f.putFailPrefix)
		f.mu.Unlock()
		if fail {
			http.Error(w, "fixture put failure", http.StatusInternalServerError)
			return
		}
		if onPut != nil {
			if err := onPut(key); err != nil {
				f.addViolation("pendingKeys check before PUT %s: %v", key, err)
				http.Error(w, "fixture pending check failure", http.StatusInternalServerError)
				return
			}
		}
		f.mu.Lock()
		f.requests = append(f.requests, "PUT "+key)
		f.objects[key] = append([]byte(nil), body...)
		f.putHeaders[key] = r.Header.Clone()
		f.mu.Unlock()
		if r.Header.Get("Authorization") == "" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			f.addViolation("PUT %s missing SigV4 Authorization", key)
		}
		if r.Header.Get("x-amz-acl") != "public-read" {
			f.addViolation("PUT %s x-amz-acl=%q", key, r.Header.Get("x-amz-acl"))
		}
		if r.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
			f.addViolation("PUT %s Cache-Control=%q", key, r.Header.Get("Cache-Control"))
		}
		if r.Header.Get("x-amz-content-sha256") == "" {
			f.addViolation("PUT %s missing x-amz-content-sha256", key)
		}
		w.Header().Set("ETag", `"fixture"`)
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete:
		f.mu.Lock()
		f.requests = append(f.requests, "DELETE "+key)
		fail := f.deleteFailPrefix != "" && strings.HasPrefix(key, f.deleteFailPrefix)
		if fail {
			f.mu.Unlock()
			http.Error(w, "fixture delete failure", http.StatusInternalServerError)
			return
		}
		delete(f.objects, key)
		f.deletes = append(f.deletes, key)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func mediaOptEnv(fake *mediaS3Fake, extra map[string]string) map[string]string {
	// Matches ops/checks/media-optimize-worker.mjs and the pinned bb6f4075 TS
	// worker env: path-style S3_ENDPOINT_URL + S3_BUCKET + S3_REGION, with no
	// S3_ENDPOINT and no S3_PUBLIC_URL.
	env := map[string]string{
		"MEDIA_OPTIMIZE_ENABLED": "true",
		"S3_ENDPOINT_URL":        fake.server.URL,
		"S3_ACCESS_KEY":          "media-s3-access",
		"S3_SECRET_KEY":          "media-s3-secret",
		"S3_BUCKET":              mediaOptBucket,
		"S3_REGION":              "us-east-1",
	}
	for key, value := range extra {
		env[key] = value
	}
	return env
}

func mediaOptFFmpegBin(name string) string {
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	for _, candidate := range []string{"/usr/bin/" + name, "/usr/local/bin/" + name} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return name
}

func mediaOptRunCommand(ctx context.Context, name string, args ...string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, mediaOptFFmpegBin(name), args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		return stdout.String(), fmt.Errorf("%s %v: %w: %s", name, args, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func mediaOptGenerateBig(ctx context.Context, path string) error {
	// Match ops/checks/media-optimize-worker.mjs: a 2 s over-limit input keeps
	// the HEVC short-clip VBV burst/bitrate validation consistent with the
	// baseline worker while still exercising all three constrained copies.
	_, err := mediaOptRunCommand(ctx, "ffmpeg",
		"-y", "-nostdin", "-hide_banner", "-loglevel", "error", "-threads", "2",
		"-f", "lavfi", "-i", "testsrc2=size=1440x1080:rate=60:duration=2",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-c:v", "libx264", "-preset", "ultrafast", "-b:v", "12M", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-shortest", path)
	return err
}

func mediaOptGenerateLate(ctx context.Context, path string) error {
	_, err := mediaOptRunCommand(ctx, "ffmpeg",
		"-y", "-nostdin", "-hide_banner", "-loglevel", "error", "-threads", "2",
		"-f", "lavfi", "-i", "testsrc2=size=640x480:rate=30:duration=1",
		"-c:v", "libx264", "-preset", "ultrafast", "-profile:v", "high", "-crf", "28",
		"-pix_fmt", "yuv420p", path)
	return err
}

func mediaOptPNGData() ([]byte, error) {
	width, height := 2400, 1600
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			offset := img.PixOffset(x, y)
			img.Pix[offset] = uint8((x*255)/width + y/11)
			img.Pix[offset+1] = uint8((y*255)/height + x/13)
			img.Pix[offset+2] = uint8(((x + y) * 255) / (width + height))
			img.Pix[offset+3] = 255
		}
	}
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func mediaOptMoovBeforeMdat(data []byte) (found bool, before bool) {
	offset := 0
	seenMoov := false
	seenMdat := false
	for offset+8 <= len(data) {
		size := int(binary.BigEndian.Uint32(data[offset : offset+4]))
		boxType := string(data[offset+4 : offset+8])
		header := 8
		if size == 1 {
			if offset+16 > len(data) {
				break
			}
			size64 := binary.BigEndian.Uint64(data[offset+8 : offset+16])
			if size64 > uint64(len(data)-offset) {
				break
			}
			size = int(size64)
			header = 16
		} else if size == 0 {
			size = len(data) - offset
		}
		if size < header || offset+size > len(data) {
			break
		}
		switch boxType {
		case "moov":
			seenMoov = true
			if seenMdat {
				return true, false
			}
		case "mdat":
			seenMdat = true
			if seenMoov {
				return true, true
			}
		}
		offset += size
	}
	return false, false
}

func mediaOptProbe(ctx context.Context, dir string, data []byte) (codec string, width, height int, fps float64, err error) {
	path := filepath.Join(dir, fmt.Sprintf("probe-%d.bin", time.Now().UnixNano()))
	if err = os.WriteFile(path, data, 0o600); err != nil {
		return "", 0, 0, 0, err
	}
	defer func() { _ = os.Remove(path) }()
	stdout, err := mediaOptRunCommand(ctx, "ffprobe",
		"-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name,width,height,avg_frame_rate",
		"-of", "json", path)
	if err != nil {
		return "", 0, 0, 0, err
	}
	var parsed struct {
		Streams []struct {
			CodecName string `json:"codec_name"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
			AvgRate   string `json:"avg_frame_rate"`
		} `json:"streams"`
	}
	if err = json.Unmarshal([]byte(stdout), &parsed); err != nil {
		return "", 0, 0, 0, err
	}
	if len(parsed.Streams) == 0 {
		return "", 0, 0, 0, fmt.Errorf("ffprobe returned no video stream: %s", stdout)
	}
	stream := parsed.Streams[0]
	parts := strings.Split(stream.AvgRate, "/")
	if len(parts) == 2 {
		num, _ := strconv.ParseFloat(parts[0], 64)
		den, _ := strconv.ParseFloat(parts[1], 64)
		if den != 0 {
			fps = num / den
		}
	}
	return stream.CodecName, stream.Width, stream.Height, fps, nil
}

func mediaOptPendingOptimize(now time.Time) bson.M {
	return bson.M{
		"status":        "pending",
		"version":       1,
		"reasons":       bson.A{},
		"attempts":      0,
		"pendingKeys":   bson.A{},
		"failedKinds":   bson.A{},
		"updatedAt":     now.UTC(),
		"nextAttemptAt": nil,
	}
}

func mediaOptAssetRow(id bson.ObjectID, key, name, mimeType, mediaType string, data []byte, createdAt time.Time, optimize any) bson.M {
	row := bson.M{
		"_id":            id,
		"s3Key":          key,
		"bucket":         mediaOptBucket,
		"bytes":          int64(len(data)),
		"originalName":   name,
		"fileName":       name,
		"mimeType":       mimeType,
		"mediaType":      mediaType,
		"scope":          "private",
		"ownerChannelID": "media-channel-ñ",
		"createdAt":      createdAt.UTC(),
		"deletedAt":      nil,
	}
	if optimize != nil {
		row["optimize"] = optimize
	}
	return row
}

func mediaOptSetPendingCheck(m *mediaCase, fake *mediaS3Fake) {
	fake.setOnPut(func(key string) error {
		count, err := m.s.DB.Collection(mediaOptAssets).CountDocuments(m.ctx, bson.M{"optimize.pendingKeys": key})
		if err != nil {
			return err
		}
		if count == 0 {
			return fmt.Errorf("variant key %q was not durably tracked before PUT", key)
		}
		return nil
	})
}

func mediaOptRequireVariants(m *mediaCase, doc bson.M, expected int) []map[string]any {
	raw := mediaAsArray(doc["variants"])
	m.require(len(raw) == expected, "variants len=%d want %d raw=%#v", len(raw), expected, raw)
	out := make([]map[string]any, 0, len(raw))
	for index, item := range raw {
		mapped := mediaAsMap(item)
		m.require(mapped != nil, "variant[%d] is not an object: %#v", index, item)
		out = append(out, mapped)
	}
	return out
}

func mediaOptCheckHeaders(m *mediaCase, fake *mediaS3Fake, key, mimeType string) {
	header := fake.headers(key)
	m.require(header != nil, "missing PUT headers for %s", key)
	m.require(header.Get("Content-Type") == mimeType, "PUT %s content-type=%q want %q", key, header.Get("Content-Type"), mimeType)
	m.require(header.Get("x-amz-acl") == "public-read", "PUT %s x-amz-acl=%q", key, header.Get("x-amz-acl"))
}

func mediaOptCheckCleanWorkDir(m *mediaCase) {
	entries, err := os.ReadDir("/tmp/dima-media-optimize")
	if os.IsNotExist(err) {
		return
	}
	m.noErr(err, "read media work directory")
	jobDirRE := regexp.MustCompile(`^job-[A-Za-z0-9]{6}$`)
	for _, entry := range entries {
		if entry.IsDir() && jobDirRE.MatchString(entry.Name()) {
			m.fail("media work directory still contains job directory %q", entry.Name())
		}
	}
}

func mediaOptimizeBody(m *mediaCase) {
	// Dry-run is inert and prints the exact description.
	dry := m.runDryRun(nil)
	m.require(strings.TrimSpace(dry.Stdout) == mediaOptDryRunText, "dry-run stdout=%q want %q", strings.TrimSpace(dry.Stdout), mediaOptDryRunText)
	m.require(!strings.Contains(dry.Stdout, "media-optimize: ready"), "dry-run printed ready: %q", dry.Stdout)
	m.require(m.count(mediaOptAssets, bson.M{}) == 0, "dry-run wrote media assets")

	s3 := mediaNewS3Fake()
	defer s3.close()

	// Invalid backfill limits fail before connecting or printing ready.
	for _, bad := range []string{"", "-1", "1.5", " 1", "1 ", "abc", "9007199254740992"} {
		res := m.runFail(mediaOptEnv(s3, map[string]string{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": bad}))
		m.require(strings.Contains(res.Stderr, "MEDIA_OPTIMIZE_BACKFILL_LIMIT must be a non-negative integer"),
			"backfill limit %q stderr=%s", bad, res.Stderr)
		m.require(!strings.Contains(res.Stdout, "media-optimize: ready"), "backfill limit %q printed ready", bad)
		m.require(len(s3.requestList()) == 0, "backfill limit %q touched S3", bad)
	}
	missingS3 := m.runFail(map[string]string{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": "0"})
	m.require(mediaContainsFold(missingS3.Stderr, "S3_"), "missing S3 startup stderr=%s", missingS3.Stderr)
	m.require(!strings.Contains(missingS3.Stdout, "media-optimize: ready"), "missing S3 printed ready")

	dir, err := os.MkdirTemp("", "media-optimize-cases-")
	m.noErr(err, "create case temp directory")
	defer func() { _ = os.RemoveAll(dir) }()

	bigPath := filepath.Join(dir, "big.mp4")
	m.noErr(mediaOptGenerateBig(m.ctx, bigPath), "generate big 1440x1080 60fps fixture")
	bigData, err := os.ReadFile(bigPath)
	m.noErr(err, "read big fixture")
	latePath := filepath.Join(dir, "late.mp4")
	m.noErr(mediaOptGenerateLate(m.ctx, latePath), "generate late-index mp4 fixture")
	lateData, err := os.ReadFile(latePath)
	m.noErr(err, "read late fixture")
	foundLate, lateFaststart := mediaOptMoovBeforeMdat(lateData)
	m.require(foundLate && !lateFaststart, "late fixture must have moov after mdat (found=%v faststart=%v)", foundLate, lateFaststart)
	pngData, err := mediaOptPNGData()
	m.noErr(err, "generate PNG fixture")
	bigKey := "media/ñandú🎬/big.mp4"
	lateKey := "media/late.mp4"
	picKey := "media/pic.png"

	// --- Big over-limit video: one asset/pass, three constrained variants, cleanup.
	m.clearCollections(mediaOptAssets, mediaOptState)
	s3.reset()
	s3.putObject(bigKey, bigData)
	mediaOptSetPendingCheck(m, s3)
	bigID := bson.NewObjectID()
	otherID := bson.NewObjectID()
	now := time.Now().UTC()
	_, err = m.s.DB.Collection(mediaOptAssets).InsertMany(m.ctx, []any{
		mediaOptAssetRow(bigID, bigKey, "big-ñandú🎬.mp4", "video/mp4", "video", bigData, now, mediaOptPendingOptimize(now)),
		mediaOptAssetRow(otherID, "media/other.png", "other.png", "image/png", "image", pngData, now.Add(-time.Hour), mediaOptPendingOptimize(now.Add(-time.Hour))),
	})
	m.noErr(err, "insert big media assets")
	orphan := filepath.Join("/tmp", "dima-media-optimize", "job-AbC123")
	m.noErr(os.MkdirAll(orphan, 0o700), "create orphan work directory")
	m.noErr(os.WriteFile(filepath.Join(orphan, "leftover"), []byte("orphan"), 0o600), "write orphan marker")
	bigEnv := mediaOptEnv(s3, map[string]string{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": "0"})
	bigRes := m.runOKTimeout(bigEnv, 120*time.Second)
	m.require(strings.Contains(bigRes.Stdout, "media-optimize: ready"), "big stdout missing ready: %s", bigRes.Stdout)
	if _, statErr := os.Stat(orphan); !os.IsNotExist(statErr) {
		m.fail("orphan work directory was not cleaned: err=%v", statErr)
	}
	mediaOptCheckCleanWorkDir(m)
	bigDoc := m.requireDoc(mediaOptAssets, bson.M{"_id": bigID}, "big asset")
	bigOptimize := mediaAsMap(bigDoc["optimize"])
	m.require(mediaString(bigOptimize["status"]) == "done", "big status=%v optimize=%+v", bigOptimize["status"], bigOptimize)
	m.require(int(m.number(bigOptimize["attempts"], "big attempts")) == 1, "big attempts=%v", bigOptimize["attempts"])
	m.require(len(mediaAsArray(bigOptimize["pendingKeys"])) == 0, "big pendingKeys=%v", bigOptimize["pendingKeys"])
	m.require(bigOptimize["claim"] == nil && bigOptimize["leaseUntil"] == nil, "big claim/lease not cleared: %+v", bigOptimize)
	bigReasons := m.stringSlice(bigOptimize["reasons"], "big reasons")
	hasFPSReason := false
	for _, reason := range bigReasons {
		if reason == "fps" || reason == "bitrate" || reason == "resolution" {
			hasFPSReason = true
		}
	}
	m.require(hasFPSReason, "big reasons=%v missing limit reason", bigReasons)
	bigVariants := mediaOptRequireVariants(m, bigDoc, 3)
	kinds := make([]string, 0, 3)
	codecByKind := map[string]string{"h264": "h264", "hevc": "hevc", "vp9": "vp9"}
	for _, variant := range bigVariants {
		kind := mediaString(variant["kind"])
		kinds = append(kinds, kind)
		m.require(variant["remux"] == false, "big variant %s remux=%v", kind, variant["remux"])
		variantKey := mediaString(variant["s3Key"])
		m.require(mediaOptVariantKeyRE.MatchString(variantKey), "big variant key=%q", variantKey)
		object, ok := s3.object(variantKey)
		m.require(ok, "big variant %s missing from S3 at %s", kind, variantKey)
		bytesValue := int64(m.number(variant["bytes"], "variant bytes"))
		m.require(bytesValue == int64(len(object)), "variant %s bytes=%d object len=%d", kind, bytesValue, len(object))
		m.require(len(object) < len(bigData), "variant %s not smaller: %d >= %d", kind, len(object), len(bigData))
		m.require(int(m.number(variant["version"], "variant version")) == 1, "variant version=%v", variant["version"])
		_, isTime := mediaAsTime(variant["createdAt"])
		m.require(isTime, "variant createdAt is not a date: %#v", variant["createdAt"])
		mimeType := mediaString(variant["mimeType"])
		mediaOptCheckHeaders(m, s3, variantKey, mimeType)
		codec, width, height, fps, err := mediaOptProbe(m.ctx, dir, object)
		m.noErr(err, "probe big variant %s", kind)
		m.require(codec == codecByKind[kind], "variant %s codec=%q", kind, codec)
		m.require(width <= 1920 && height <= 1080, "variant %s dimensions=%dx%d > 1920x1080", kind, width, height)
		m.require((width <= height && width <= 1080) || (height <= width && height <= 1080), "variant %s short side exceeds 1080: %dx%d", kind, width, height)
		m.require(fps <= 30.1, "variant %s fps=%v > 30", kind, fps)
		m.require(int(m.number(variant["width"], "variant width")) == width && int(m.number(variant["height"], "variant height")) == height,
			"variant %s stored dimensions=%vx%v probe=%dx%d", kind, variant["width"], variant["height"], width, height)
	}
	sort.Strings(kinds)
	m.require(mediaEqualStrings(kinds, []string{"h264", "hevc", "vp9"}), "big variant kinds=%v", kinds)
	m.require(len(s3.violationList()) == 0, "S3 violations for big asset: %v", s3.violationList())
	otherDoc := m.requireDoc(mediaOptAssets, bson.M{"_id": otherID}, "other asset")
	otherOptimize := mediaAsMap(otherDoc["optimize"])
	m.require(mediaString(otherOptimize["status"]) == "pending" && int(m.number(otherOptimize["attempts"], "other attempts")) == 0,
		"one asset/pass updated older asset: %+v", otherOptimize)
	m.require(otherDoc["variants"] == nil, "older asset unexpectedly got variants")
	for _, request := range s3.requestList() {
		m.require(!strings.Contains(request, "other.png"), "older asset was fetched: %s", request)
	}

	// --- Late-index H.264 MP4: single faststart remux copy with moov before mdat.
	m.clearCollections(mediaOptAssets, mediaOptState)
	s3.reset()
	s3.putObject(lateKey, lateData)
	mediaOptSetPendingCheck(m, s3)
	lateID := bson.NewObjectID()
	now = time.Now().UTC()
	_, err = m.s.DB.Collection(mediaOptAssets).InsertOne(m.ctx,
		mediaOptAssetRow(lateID, lateKey, "late.mp4", "video/mp4", "video", lateData, now, mediaOptPendingOptimize(now)))
	m.noErr(err, "insert late asset")
	lateRes := m.runOKTimeout(mediaOptEnv(s3, map[string]string{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": "0"}), 60*time.Second)
	m.require(strings.Contains(lateRes.Stdout, "media-optimize: ready"), "late stdout missing ready")
	lateDoc := m.requireDoc(mediaOptAssets, bson.M{"_id": lateID}, "late asset")
	lateOptimize := mediaAsMap(lateDoc["optimize"])
	m.require(mediaString(lateOptimize["status"]) == "done" && len(mediaAsArray(lateOptimize["pendingKeys"])) == 0,
		"late optimize=%+v", lateOptimize)
	lateVariants := mediaOptRequireVariants(m, lateDoc, 1)
	m.require(mediaString(lateVariants[0]["kind"]) == "h264" && lateVariants[0]["remux"] == true,
		"late variant=%+v want h264 remux", lateVariants[0])
	lateVariantKey := mediaString(lateVariants[0]["s3Key"])
	lateObject, ok := s3.object(lateVariantKey)
	m.require(ok, "late variant missing from S3")
	m.require(int64(m.number(lateVariants[0]["bytes"], "late variant bytes")) == int64(len(lateObject)), "late variant bytes mismatch")
	m.require(int64(m.number(lateVariants[0]["bytes"], "late variant bytes")) == int64(len(lateObject)), "late variant bytes mismatch")
	remuxFound, remuxFaststart := mediaOptMoovBeforeMdat(lateObject)
	m.require(remuxFound && remuxFaststart, "remuxed mp4 must have moov before mdat (found=%v faststart=%v)", remuxFound, remuxFaststart)
	codec, _, _, fps, err := mediaOptProbe(m.ctx, dir, lateObject)
	m.noErr(err, "probe late variant")
	m.require(codec == "h264" && fps <= 30.1, "late variant codec=%q fps=%v", codec, fps)
	mediaOptCheckHeaders(m, s3, lateVariantKey, "video/mp4")
	m.require(len(s3.violationList()) == 0, "S3 violations for late asset: %v", s3.violationList())
	mediaOptCheckCleanWorkDir(m)

	// --- PNG image: single WebP copy fitting 1920x1080.
	m.clearCollections(mediaOptAssets, mediaOptState)
	s3.reset()
	s3.putObject(picKey, pngData)
	mediaOptSetPendingCheck(m, s3)
	picID := bson.NewObjectID()
	now = time.Now().UTC()
	_, err = m.s.DB.Collection(mediaOptAssets).InsertOne(m.ctx,
		mediaOptAssetRow(picID, picKey, "pic.png", "image/png", "image", pngData, now, mediaOptPendingOptimize(now)))
	m.noErr(err, "insert pic asset")
	m.runOKTimeout(mediaOptEnv(s3, map[string]string{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": "0"}), 60*time.Second)
	picDoc := m.requireDoc(mediaOptAssets, bson.M{"_id": picID}, "pic asset")
	picOptimize := mediaAsMap(picDoc["optimize"])
	m.require(mediaString(picOptimize["status"]) == "done" && len(mediaAsArray(picOptimize["pendingKeys"])) == 0,
		"pic optimize=%+v", picOptimize)
	picVariants := mediaOptRequireVariants(m, picDoc, 1)
	m.require(mediaString(picVariants[0]["kind"]) == "webp" && picVariants[0]["remux"] == false, "pic variant=%+v", picVariants[0])
	picVariantKey := mediaString(picVariants[0]["s3Key"])
	picObject, ok := s3.object(picVariantKey)
	m.require(ok, "webp variant missing from S3")
	m.require(int64(m.number(picVariants[0]["bytes"], "pic variant bytes")) == int64(len(picObject)), "pic variant bytes mismatch")
	m.require(len(picObject) < len(pngData), "webp copy not smaller than png: %d >= %d", len(picObject), len(pngData))
	codec, width, height, _, err := mediaOptProbe(m.ctx, dir, picObject)
	m.noErr(err, "probe webp variant")
	m.require(codec == "webp", "webp codec=%q", codec)
	m.require(width <= 1920 && height <= 1080, "webp dimensions=%dx%d", width, height)
	mediaOptCheckHeaders(m, s3, picVariantKey, "image/webp")
	m.require(len(s3.violationList()) == 0, "S3 violations for pic asset: %v", s3.violationList())

	// --- Backfill canary: limit 1 converts exactly one legacy asset and keeps the counter durable.
	m.clearCollections(mediaOptAssets, mediaOptState)
	s3.reset()
	legacyAKey := "media/legacy-a.png"
	legacyBKey := "media/legacy-b.png"
	s3.putObject(legacyAKey, pngData)
	s3.putObject(legacyBKey, pngData)
	mediaOptSetPendingCheck(m, s3)
	legacyA := bson.NewObjectID()
	legacyB := bson.NewObjectID()
	now = time.Now().UTC()
	_, err = m.s.DB.Collection(mediaOptAssets).InsertMany(m.ctx, []any{
		mediaOptAssetRow(legacyA, legacyAKey, "legacy-a.png", "image/png", "image", pngData, now.Add(-time.Minute), nil),
		mediaOptAssetRow(legacyB, legacyBKey, "legacy-b.png", "image/png", "image", pngData, now.Add(-2*time.Minute), nil),
	})
	m.noErr(err, "insert legacy assets")
	limitEnv := mediaOptEnv(s3, map[string]string{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": "1"})
	m.runOKTimeout(limitEnv, 60*time.Second)
	docA := m.requireDoc(mediaOptAssets, bson.M{"_id": legacyA}, "legacy A")
	docB := m.requireDoc(mediaOptAssets, bson.M{"_id": legacyB}, "legacy B")
	optA := mediaAsMap(docA["optimize"])
	m.require(optA != nil && mediaString(optA["status"]) == "done", "backfill A optimize=%+v", optA)
	m.require(docB["optimize"] == nil, "backfill B unexpectedly converted: %#v", docB["optimize"])
	counter := m.requireDoc(mediaOptState, bson.M{"_id": "backfill"}, "backfill counter")
	m.require(int(m.number(counter["used"], "backfill used")) == 1, "backfill counter=%+v want used 1", counter)
	requestsBefore := len(s3.requestList())
	m.runOKTimeout(limitEnv, 60*time.Second)
	docB = m.requireDoc(mediaOptAssets, bson.M{"_id": legacyB}, "legacy B after second pass")
	m.require(docB["optimize"] == nil, "backfill B converted past the durable limit: %#v", docB["optimize"])
	m.require(len(s3.requestList()) == requestsBefore, "second limited pass touched S3: %v", s3.requestList()[requestsBefore:])
	m.require(len(s3.violationList()) == 0, "S3 violations for backfill: %v", s3.violationList())

	// Absent limit is Infinity: two legacy assets convert across passes.
	m.clearCollections(mediaOptAssets, mediaOptState)
	s3.reset()
	s3.putObject(legacyAKey, pngData)
	s3.putObject(legacyBKey, pngData)
	mediaOptSetPendingCheck(m, s3)
	_, err = m.s.DB.Collection(mediaOptAssets).InsertMany(m.ctx, []any{
		mediaOptAssetRow(bson.NewObjectID(), legacyAKey, "legacy-a.png", "image/png", "image", pngData, now.Add(-time.Minute), nil),
		mediaOptAssetRow(bson.NewObjectID(), legacyBKey, "legacy-b.png", "image/png", "image", pngData, now.Add(-2*time.Minute), nil),
	})
	m.noErr(err, "insert unlimited legacy assets")
	unlimitedEnv := mediaOptEnv(s3, map[string]string{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": "0"})
	// Limit 0 means no backfill, proving the counter gate also (setup creates no budget for 0).
	m.runOKTimeout(unlimitedEnv, 60*time.Second)
	m.require(m.count(mediaOptAssets, bson.M{"optimize": nil}) == 2, "limit 0 converted a legacy asset")
	s3.reset()
	s3.putObject(legacyAKey, pngData)
	s3.putObject(legacyBKey, pngData)
	mediaOptSetPendingCheck(m, s3)
	noLimitEnv := mediaOptEnv(s3, nil)
	m.runOKTimeout(noLimitEnv, 60*time.Second)
	m.runOKTimeout(noLimitEnv, 60*time.Second)
	m.require(m.count(mediaOptAssets, bson.M{"optimize.status": "done"}) == 2, "absent backfill limit did not convert both legacy assets")
	m.require(len(s3.violationList()) == 0, "S3 violations for unlimited backfill: %v", s3.violationList())

	// --- Deletion sweep: deletes source, recorded, pending and variant keys and the tombstone.
	m.clearCollections(mediaOptAssets, mediaOptState)
	s3.reset()
	goneKeys := []string{"media/gone/source.mp4", "media/gone/extra.bin", "media/gone/pending.bin", "media/gone/variant.mp4"}
	for _, key := range goneKeys {
		s3.putObject(key, []byte("tombstoned"))
	}
	tombstoneID := bson.NewObjectID()
	now = time.Now().UTC()
	requestedAt := now.Add(-11 * time.Minute)
	_, err = m.s.DB.Collection(mediaOptAssets).InsertOne(m.ctx, bson.M{
		"_id":          tombstoneID,
		"s3Key":        goneKeys[0],
		"bucket":       mediaOptBucket,
		"bytes":        int64(10),
		"originalName": "gone.mp4",
		"fileName":     "gone.mp4",
		"mimeType":     "video/mp4",
		"mediaType":    "video",
		"scope":        "private",
		"createdAt":    now.Add(-time.Hour),
		"deletedAt":    requestedAt,
		"deletion":     bson.M{"requestedAt": requestedAt, "keys": bson.A{goneKeys[1]}},
		"optimize":     bson.M{"pendingKeys": bson.A{goneKeys[2]}},
		"variants":     bson.A{bson.M{"s3Key": goneKeys[3], "kind": "h264"}},
	})
	m.noErr(err, "insert tombstone asset")
	sweepRes := m.runOKTimeout(mediaOptEnv(s3, map[string]string{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": "0"}), 60*time.Second)
	m.require(strings.Contains(sweepRes.Stdout, "media-optimize: ready"), "sweep stdout missing ready")
	if m.count(mediaOptAssets, bson.M{"_id": tombstoneID}) != 0 {
		m.fail("tombstone asset was not deleted")
	}
	for _, key := range goneKeys {
		if _, exists := s3.object(key); exists {
			m.fail("tombstoned key %q still exists in S3", key)
		}
	}
	deleted := s3.deleteList()
	deletedSorted := mediaSortedStrings(deleted)
	m.require(mediaEqualStrings(deletedSorted, mediaSortedStrings(goneKeys)), "deleted keys=%v want %v", deleted, goneKeys)

	// Deletion failure keeps the retry record and schedules +5m with attempts=1.
	m.clearCollections(mediaOptAssets, mediaOptState)
	s3.reset()
	failKey := "media/failgone/source.bin"
	s3.putObject(failKey, []byte("tombstoned"))
	s3.setDeleteFailPrefix("media/failgone/")
	failTombID := bson.NewObjectID()
	now = time.Now().UTC()
	requestedAt = now.Add(-11 * time.Minute)
	_, err = m.s.DB.Collection(mediaOptAssets).InsertOne(m.ctx, bson.M{
		"_id":          failTombID,
		"s3Key":        failKey,
		"bucket":       mediaOptBucket,
		"bytes":        int64(10),
		"originalName": "failgone.bin",
		"fileName":     "failgone.bin",
		"mimeType":     "application/octet-stream",
		"mediaType":    "image",
		"scope":        "private",
		"createdAt":    now.Add(-time.Hour),
		"deletedAt":    requestedAt,
		"deletion":     bson.M{"requestedAt": requestedAt},
	})
	m.noErr(err, "insert failing tombstone")
	sweepStart := time.Now().UTC()
	_ = m.runFail(mediaOptEnv(s3, map[string]string{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": "0"}))
	sweepEnd := time.Now().UTC()
	failTomb := m.requireDoc(mediaOptAssets, bson.M{"_id": failTombID}, "failing tombstone")
	deletion := mediaAsMap(failTomb["deletion"])
	m.require(int(m.number(deletion["attempts"], "deletion attempts")) == 1, "deletion attempts=%v want 1", deletion["attempts"])
	nextAttempt := m.timeValue(deletion["nextAttemptAt"], "deletion nextAttemptAt")
	m.require(nextAttempt.After(sweepStart.Add(4*time.Minute)) && nextAttempt.Before(sweepEnd.Add(6*time.Minute)),
		"deletion nextAttemptAt=%s want about +5m", nextAttempt)
	if _, exists := s3.object(failKey); !exists {
		m.fail("failed deletion removed object from fixture S3")
	}

	// --- Per-asset S3 upload failure is recorded and retried on restart.
	m.clearCollections(mediaOptAssets, mediaOptState)
	s3.reset()
	failAssetKey := "media/fail/fail.mp4"
	s3.putObject(failAssetKey, lateData)
	mediaOptSetPendingCheck(m, s3)
	s3.setPutFailPrefix("media/fail/opt/")
	failAssetID := bson.NewObjectID()
	now = time.Now().UTC()
	_, err = m.s.DB.Collection(mediaOptAssets).InsertOne(m.ctx,
		mediaOptAssetRow(failAssetID, failAssetKey, "fail.mp4", "video/mp4", "video", lateData, now, mediaOptPendingOptimize(now)))
	m.noErr(err, "insert failing upload asset")
	failStart := time.Now().UTC()
	failRes := m.runOnceTimeout(mediaOptEnv(s3, map[string]string{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": "0"}), 60*time.Second)
	m.require(!failRes.OK() && failRes.ExitCode != 0, "failed asset pass unexpectedly succeeded stdout=%s stderr=%s", failRes.Stdout, failRes.Stderr)
	failEnd := time.Now().UTC()
	failDoc := m.requireDoc(mediaOptAssets, bson.M{"_id": failAssetID}, "failing upload asset")
	failOptimize := mediaAsMap(failDoc["optimize"])
	m.require(mediaString(failOptimize["status"]) == "pending", "failed upload status=%v", failOptimize["status"])
	m.require(int(m.number(failOptimize["attempts"], "failed upload attempts")) == 1, "failed upload attempts=%v", failOptimize["attempts"])
	m.require(len(mediaAsArray(failOptimize["pendingKeys"])) == 0, "failed upload pendingKeys=%v", failOptimize["pendingKeys"])
	failKinds := m.stringSlice(failOptimize["failedKinds"], "failedKinds")
	m.require(len(failKinds) == 1 && failKinds[0] == "h264", "failedKinds=%v want [h264]", failKinds)
	lastError := mediaString(failOptimize["lastError"])
	m.require(strings.Contains(lastError, "S3 PutObject failed with status 500"), "lastError=%q", lastError)
	nextRetry := m.timeValue(failOptimize["nextAttemptAt"], "failed upload nextAttemptAt")
	m.require(nextRetry.After(failStart.Add(9*time.Minute)) && nextRetry.Before(failEnd.Add(11*time.Minute)),
		"failed upload nextAttemptAt=%s want about +10m", nextRetry)
	m.require(failDoc["variants"] == nil, "failed upload wrote variants=%#v", failDoc["variants"])
	if _, exists := s3.object(failAssetKey); !exists {
		m.fail("source object disappeared after failed upload")
	}
	// Fix S3 and resume the recorded pending retry after its due time.
	s3.setPutFailPrefix("")
	_, err = m.s.DB.Collection(mediaOptAssets).UpdateOne(m.ctx,
		bson.M{"_id": failAssetID},
		bson.M{"$set": bson.M{"optimize.nextAttemptAt": time.Now().Add(-time.Second).UTC()}})
	m.noErr(err, "expedite failed asset retry")
	m.runOKTimeout(mediaOptEnv(s3, map[string]string{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": "0"}), 60*time.Second)
	retriedDoc := m.requireDoc(mediaOptAssets, bson.M{"_id": failAssetID}, "retried asset")
	retriedOptimize := mediaAsMap(retriedDoc["optimize"])
	m.require(mediaString(retriedOptimize["status"]) == "done", "retried status=%v", retriedOptimize["status"])
	m.require(int(m.number(retriedOptimize["attempts"], "retried attempts")) == 2, "retried attempts=%v", retriedOptimize["attempts"])
	m.require(len(mediaAsArray(retriedOptimize["pendingKeys"])) == 0, "retried pendingKeys=%v", retriedOptimize["pendingKeys"])
	m.require(retriedOptimize["lastError"] == nil, "retried lastError=%#v", retriedOptimize["lastError"])
	retriedVariants := mediaOptRequireVariants(m, retriedDoc, 1)
	m.require(mediaString(retriedVariants[0]["kind"]) == "h264" && retriedVariants[0]["remux"] == true, "retried variant=%+v", retriedVariants[0])
	mediaOptCheckCleanWorkDir(m)
	m.require(len(s3.violationList()) == 0, "S3 violations for failing asset scenario: %v", s3.violationList())
}
