package operations

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"dimacron/internal/doc"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Keep all payload keys explicit for Dragonfly's declared-key atomic mode.
const resetSession = `-- DIMA032_RESET
local previous = redis.call('GET', KEYS[1]) or ''
local waiting = redis.call('ZRANGE', KEYS[2], 0, -1)
local processing = redis.call('GET', KEYS[3])
redis.call('SET', KEYS[1], ARGV[1])
for i = 2, #KEYS do redis.call('DEL', KEYS[i]) end
if processing then table.insert(waiting, processing) end
table.insert(waiting, 1, previous)
return waiting`

const cleanOld = `-- DIMA032_CLEAN_OLD
for _, key in ipairs(KEYS) do
 local raw = redis.call('GET', key)
 if raw then
  local ok, item = pcall(cjson.decode, raw)
  if not ok or type(item) ~= 'table' or item.queueSession == nil or item.queueSession == cjson.null or item.queueSession == ARGV[1] then
   redis.call('DEL', key)
  end
 end
end
return 1`

func resetSpeech(ctx context.Context, c *redis.Client, id, session string) error {
	prefix := "twitch:" + id + ":tts:"
	payload := prefix + "queue:data:"
	orphans, err := matching(ctx, c, payload+"*")
	if err != nil {
		return err
	}
	return rotateSession(ctx, c.Eval, prefix, session, orphans)
}

type evalScript func(context.Context, string, []string, ...any) *redis.Cmd

func rotateSession(ctx context.Context, eval evalScript, prefix, session string, orphans []string) error {
	payload := prefix + "queue:data:"
	keys := []string{prefix + "session", prefix + "queue", prefix + "processing", prefix + "connected", prefix + "last_cleanup"}
	old, err := eval(ctx, resetSession, append(keys, orphans...), session).StringSlice()
	if err != nil {
		return err
	}
	if len(old) == 0 {
		return errors.New("missing old session marker")
	}
	seen := map[string]bool{}
	var stale []string
	for _, item := range old[1:] {
		if !seen[item] {
			seen[item] = true
			stale = append(stale, payload+item)
		}
	}
	for batch := range slices.Chunk(stale, 128) {
		if err := eval(ctx, cleanOld, batch, old[0]).Err(); err != nil {
			return err
		}
	}
	return nil
}

func (s *service) speech(ctx context.Context, c *redis.Client, id string) error {
	session := doc.NewUUID()
	const base = "/app/dist/server/routes/public/speech"
	dir := filepath.Join(base, id)
	var old []os.DirEntry
	// Snapshot files before the session change. Refuse channel-directory symlinks.
	var root *os.Root
	if info, err := os.Lstat(dir); err == nil && info.IsDir() {
		root, _ = os.OpenRoot(dir)
		if root != nil {
			defer root.Close()
			if f, err := root.Open("."); err == nil {
				old, _ = f.ReadDir(-1)
				f.Close()
			}
		}
	}
	if err := resetSpeech(ctx, c, id, session); err != nil {
		return err
	}
	for _, f := range old {
		if !f.Type().IsRegular() {
			continue
		}
		if err := root.Remove(f.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if root != nil {
		_ = syscall.Rmdir(dir)
	}
	message, err := doc.MarshalString(bson.D{{Key: "channelID", Value: id}, {Key: "session", Value: session}, {Key: "timestamp", Value: s.env.Clock.Now().UnixMilli()}})
	if err != nil {
		return err
	}
	return c.Publish(ctx, "tts:session-ended:v1", message).Err()
}
