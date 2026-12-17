package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"dimacron/checks/lab"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	defenseSecretKey    = "0123456789abcdef0123456789abcdef"
	defenseBotID        = "698614112"
	defenseClientID     = "fixture-client-id"
	defenseClientSecret = "fixture-client-secret"
	defenseDay          = 24 * time.Hour
	defenseReceiptQ     = "cron:ai-usage-receipts:queue"
)

type defenseCase struct {
	ctx context.Context
	*lab.Suite
}

func defenseSHA256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func defenseMustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("defenseMustJSON: %v", err))
	}
	return string(b)
}

func defenseActionID(channelID, eventID, kind string) string {
	if kind == "" {
		kind = "ban"
	}
	return defenseSHA256Hex([]byte(defenseMustJSON([]string{channelID, eventID, kind})))
}

func defenseAttackLogObjectID(channelID, version string) (bson.ObjectID, error) {
	raw := []byte(defenseMustJSON([]any{"follow-defense-state", channelID, []string{"version", version}}))
	sum := sha256.Sum256(raw)
	return bson.ObjectIDFromHex(hex.EncodeToString(sum[:12]))
}

func defenseModerationDecisionID(channelID, messageID, ruleID string) string {
	return defenseSHA256Hex([]byte(defenseMustJSON([]string{channelID, messageID, ruleID})))
}

func defenseVariationKey(channelID, term string) string {
	return defenseSHA256Hex([]byte(defenseMustJSON([]string{channelID, term, "spelling-variants-v1"})))
}

// defenseEncryptToken matches dimabot/src/utils/crypto.ts AES-256-CTR format.
func defenseEncryptToken(secretKey, plaintext string) (bson.M, error) {
	if plaintext == "" {
		return bson.M{"iv": "", "content": ""}, nil
	}
	key := make([]byte, 32)
	for i := range key {
		key[i] = ' '
	}
	copy(key, []byte(secretKey))
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	out := make([]byte, len(plaintext))
	cipher.NewCTR(block, iv).XORKeyStream(out, []byte(plaintext))
	return bson.M{
		"iv":      hex.EncodeToString(iv),
		"content": hex.EncodeToString(out),
	}, nil
}

func defenseDecryptToken(secretKey, ivHex, contentHex string) (string, error) {
	if ivHex == "" || contentHex == "" {
		return "", nil
	}
	key := make([]byte, 32)
	for i := range key {
		key[i] = ' '
	}
	copy(key, []byte(secretKey))
	iv, err := hex.DecodeString(ivHex)
	if err != nil {
		return "", err
	}
	ciphertext, err := hex.DecodeString(contentHex)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	out := make([]byte, len(ciphertext))
	cipher.NewCTR(block, iv).XORKeyStream(out, ciphertext)
	return string(out), nil
}

func defenseNear(got, want, eps float64) bool {
	return math.Abs(got-want) <= eps
}

func defenseWriteJSON(w http.ResponseWriter, status int, headers map[string]string, payload any) {
	for k, v := range headers {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if payload != nil {
		_ = json.NewEncoder(w).Encode(payload)
	}
}

func (d defenseCase) count(collection string, filter bson.M, want int64) error {
	got, err := d.DB.Collection(collection).CountDocuments(d.ctx, filter)
	if err != nil {
		return fmt.Errorf("count %s: %w", collection, err)
	}
	if got != want {
		keys := make([]string, 0, len(filter))
		for k := range filter {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		return fmt.Errorf("%s matching %v: got %d, want %d", collection, keys, got, want)
	}
	return nil
}

func (d defenseCase) findOne(collection string, filter bson.M, out any) error {
	if err := d.DB.Collection(collection).FindOne(d.ctx, filter).Decode(out); err != nil {
		return fmt.Errorf("findOne %s: %w", collection, err)
	}
	return nil
}

func (d defenseCase) absentKeys(keys ...string) error {
	var errs []error
	for _, key := range keys {
		n, err := d.Redis.Exists(d.ctx, key).Result()
		if err != nil {
			errs = append(errs, fmt.Errorf("exists %s: %w", key, err))
			continue
		}
		if n != 0 {
			errs = append(errs, fmt.Errorf("expected redis key %q to be absent", key))
		}
	}
	return errors.Join(errs...)
}

func (d defenseCase) keyValue(key, want string) error {
	got, err := d.Redis.Get(d.ctx, key).Result()
	if err != nil {
		return fmt.Errorf("get %s: %w", key, err)
	}
	if got != want {
		return fmt.Errorf("redis %s: got %q, want %q", key, got, want)
	}
	return nil
}

func (d defenseCase) keyTTLBetween(key string, minTTL, maxTTL time.Duration) error {
	ttl, err := d.Redis.TTL(d.ctx, key).Result()
	if err != nil {
		return fmt.Errorf("ttl %s: %w", key, err)
	}
	if ttl < minTTL || ttl > maxTTL {
		return fmt.Errorf("redis %s ttl: got %v, want [%v, %v]", key, ttl, minTTL, maxTTL)
	}
	return nil
}

func (d defenseCase) zScore(key, member string) (float64, bool, error) {
	score, err := d.Redis.ZScore(d.ctx, key, member).Result()
	if errors.Is(err, redis.Nil) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("zscore %s %s: %w", key, member, err)
	}
	return score, true, nil
}

func (d defenseCase) zCard(key string, want int64) error {
	got, err := d.Redis.ZCard(d.ctx, key).Result()
	if err != nil {
		return fmt.Errorf("zcard %s: %w", key, err)
	}
	if got != want {
		return fmt.Errorf("zcard %s: got %d, want %d", key, got, want)
	}
	return nil
}

func (d defenseCase) listJSON(key string) ([]map[string]any, error) {
	items, err := d.Redis.LRange(d.ctx, key, 0, -1).Result()
	if err != nil {
		return nil, fmt.Errorf("lrange %s: %w", key, err)
	}
	out := make([]map[string]any, 0, len(items))
	for i, raw := range items {
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			return nil, fmt.Errorf("parse %s[%d]: %w", key, i, err)
		}
		out = append(out, row)
	}
	return out, nil
}

func defenseIndexKeyString(key bson.D) string {
	names := make([]string, 0, len(key))
	for _, p := range key {
		switch fmt.Sprint(p.Value) {
		case "1":
			names = append(names, p.Key)
		case "-1":
			names = append(names, "-"+p.Key)
		default:
			names = append(names, "?"+p.Key)
		}
	}
	return strings.Join(names, " ")
}

// index checks ordered key fields, unique flag, and expireAfterSeconds=0 TTL independently of index name.
func (d defenseCase) index(collection, fields string, unique, ttlZero bool) error {
	cursor, err := d.DB.Collection(collection).Indexes().List(d.ctx)
	if err != nil {
		return fmt.Errorf("list indexes %s: %w", collection, err)
	}
	defer cursor.Close(d.ctx)
	for cursor.Next(d.ctx) {
		var idx struct {
			Key    bson.D `bson:"key"`
			Unique bool   `bson:"unique"`
			TTL    *int64 `bson:"expireAfterSeconds"`
		}
		if err := cursor.Decode(&idx); err != nil {
			return fmt.Errorf("decode index %s: %w", collection, err)
		}
		if defenseIndexKeyString(idx.Key) != fields {
			continue
		}
		if idx.Unique != unique {
			continue
		}
		if ttlZero && (idx.TTL == nil || *idx.TTL != 0) {
			continue
		}
		if !ttlZero && idx.TTL != nil {
			continue
		}
		return nil
	}
	if err := cursor.Err(); err != nil {
		return fmt.Errorf("iterate indexes %s: %w", collection, err)
	}
	return fmt.Errorf("%s missing index (%s, unique=%v, ttl0=%v)", collection, fields, unique, ttlZero)
}

func (d defenseCase) partialUniqueIndex(collection, fields, partialField, partialValue string) error {
	cursor, err := d.DB.Collection(collection).Indexes().List(d.ctx)
	if err != nil {
		return fmt.Errorf("list indexes %s: %w", collection, err)
	}
	defer cursor.Close(d.ctx)
	for cursor.Next(d.ctx) {
		var idx struct {
			Key     bson.D `bson:"key"`
			Unique  bool   `bson:"unique"`
			Partial bson.M `bson:"partialFilterExpression"`
		}
		if err := cursor.Decode(&idx); err != nil {
			return fmt.Errorf("decode index %s: %w", collection, err)
		}
		if defenseIndexKeyString(idx.Key) == fields && idx.Unique && fmt.Sprint(idx.Partial[partialField]) == partialValue {
			return nil
		}
	}
	if err := cursor.Err(); err != nil {
		return fmt.Errorf("iterate indexes %s: %w", collection, err)
	}
	return fmt.Errorf("%s missing partial unique index (%s where %s=%s)", collection, fields, partialField, partialValue)
}

func (d defenseCase) noTTLIndex(collection string) error {
	cursor, err := d.DB.Collection(collection).Indexes().List(d.ctx)
	if err != nil {
		return fmt.Errorf("list indexes %s: %w", collection, err)
	}
	defer cursor.Close(d.ctx)
	for cursor.Next(d.ctx) {
		var idx struct {
			Name string `bson:"name"`
			TTL  *int64 `bson:"expireAfterSeconds"`
		}
		if err := cursor.Decode(&idx); err != nil {
			return fmt.Errorf("decode index %s: %w", collection, err)
		}
		if idx.TTL != nil {
			return fmt.Errorf("%s must not define TTL index %q (expireAfterSeconds=%d)", collection, idx.Name, *idx.TTL)
		}
	}
	return cursor.Err()
}

// defenseFastClock starts anchored to real UTC time and fast-forwards Sleep calls
// while delegating After to real timers so watchdogs never fire prematurely.
type defenseFastClock struct {
	mu  sync.Mutex
	now time.Time
}

func defenseNewFastClock() *defenseFastClock {
	return &defenseFastClock{now: time.Now().UTC().Truncate(time.Millisecond)}
}

func (c *defenseFastClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *defenseFastClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d > 0 {
		c.mu.Lock()
		c.now = c.now.Add(d)
		c.mu.Unlock()
	}
	return nil
}

func (c *defenseFastClock) After(d time.Duration) <-chan time.Time {
	return time.After(d)
}
