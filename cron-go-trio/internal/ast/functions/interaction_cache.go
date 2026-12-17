package functions

import (
	"encoding/json"
	"sync"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"github.com/redis/go-redis/v9"
)

type interactionFlightKey struct {
	env *core.Env
	key string
}
type interactionFlight struct {
	started  int64
	done     chan struct{}
	snapshot *interactionSnapshot
}

var interactionPending = struct {
	sync.Mutex
	flights map[interactionFlightKey]*interactionFlight
}{flights: map[interactionFlightKey]*interactionFlight{}}

const interactionStoreScript = `
if (redis.call('HGET', KEYS[1], 'generation') or '') ~= ARGV[1] then return 0 end
redis.call('HSET', KEYS[1], 'id', ARGV[2], 'started', ARGV[3], 'rank', ARGV[4], 'total', ARGV[5], 'at', ARGV[6], 'generation', ARGV[7], 'json', ARGV[8])
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[9]))
return 1`
const interactionForgetScript = `
redis.call('DEL', KEYS[1])
redis.call('HSET', KEYS[1], 'generation', ARGV[1])
redis.call('EXPIRE', KEYS[1], 300)
return 1`

func interactionForget(c *ast.Call, d Deps, kind string) {
	key := "twitch:" + c.Exec.BroadcasterID + ":" + kind + ":snapshot"
	interactionPending.Lock()
	delete(interactionPending.flights, interactionFlightKey{d.Env, key})
	interactionPending.Unlock()
	if client, err := cache(c, d); err == nil {
		client.Eval(c.Ctx, interactionForgetScript, []string{key}, doc.NewUUID())
	}
}

func interactionStored(c *ast.Call, client *redis.Client, key, kind string) (*interactionSnapshot, string) {
	if client == nil {
		return nil, ""
	}
	fields, err := client.HMGet(c.Ctx, key, "json", "generation").Result()
	if err != nil || len(fields) != 2 {
		return nil, ""
	}
	gen := doc.String(fields[1])
	var s interactionSnapshot
	if json.Unmarshal([]byte(doc.String(fields[0])), &s) != nil || s.Kind != kind || s.Status == "" || s.Options == nil || s.At == 0 {
		return nil, gen
	}
	return &s, gen
}

func (s *interactionSnapshot) ttl(fed bool, now int64) int {
	if fed && s.ID != "" && !(s.Status == "active" && s.Ends != nil && now > *s.Ends+10000) {
		return 3600
	}
	return 5
}

func interactionRead(c *ast.Call, d Deps, kind string, now int64) *interactionSnapshot {
	id := c.Exec.BroadcasterID
	if id == "" {
		return interactionFromHelix(kind, nil, false, now)
	}
	key := "twitch:" + id + ":" + kind + ":snapshot"
	client, _ := cache(c, d)
	stored, gen := interactionStored(c, client, key, kind)
	if stored != nil {
		fed := stored.ID != "" && interactionFed(c, d, client, kind)
		if now-stored.At < 5000 || stored.ttl(fed, now) == 3600 {
			return stored
		}
	}
	flightKey := interactionFlightKey{d.Env, key}
	interactionPending.Lock()
	if f := interactionPending.flights[flightKey]; f != nil && now-f.started < 10000 {
		interactionPending.Unlock()
		select {
		case <-c.Ctx.Done():
			return interactionFromHelix(kind, nil, false, now)
		case <-f.done:
			return f.snapshot
		}
	}
	f := &interactionFlight{started: now, done: make(chan struct{}), snapshot: interactionFromHelix(kind, nil, false, now)}
	interactionPending.flights[flightKey] = f
	interactionPending.Unlock()
	defer func() {
		interactionPending.Lock()
		if interactionPending.flights[flightKey] == f {
			delete(interactionPending.flights, flightKey)
		}
		close(f.done)
		interactionPending.Unlock()
	}()
	started := d.Env.Clock.Now().UnixMilli()
	row, _, none := channelCurrent(c, d, kind)
	s := interactionFromHelix(kind, row, none, started)
	f.snapshot = s
	if client == nil {
		return s
	}
	if kind == "poll" && s.Status == "ended" && client.Get(c.Ctx, "twitch:"+id+":poll:canceled:"+s.ID).Val() != "" {
		s.Status = "canceled"
	}
	fed := s.Status != "unavailable" && interactionFed(c, d, client, kind)
	ttl := s.ttl(fed, d.Env.Clock.Now().UnixMilli())
	rank := map[string]int{"ended": 2, "canceled": 2, "locked": 1, "active": 0, "none": -1, "unavailable": -1}[s.Status]
	raw, err := doc.Marshal(s)
	if err != nil {
		return s
	}
	ok, err := client.Eval(c.Ctx, interactionStoreScript, []string{key}, gen, s.ID, s.Started, rank, s.total(), s.At, doc.NewUUID(), raw, ttl).Int()
	if err == nil && ok == 0 {
		if current, _ := interactionStored(c, client, key, kind); current != nil {
			f.snapshot = current
		}
	}
	return f.snapshot
}

func interactionFed(c *ast.Call, d Deps, client *redis.Client, kind string) bool {
	if client == nil {
		return false
	}
	key := "twitch:" + c.Exec.BroadcasterID + ":" + kind + ":feed"
	known := client.Get(c.Ctx, key).Val()
	if known == "1" {
		return true
	}
	types := []string{"channel." + kind + ".begin", "channel." + kind + ".progress", "channel." + kind + ".end"}
	if kind == "prediction" {
		types = append(types, "channel.prediction.lock")
	}
	if known != "0" {
		if interactionSubscribed(c, d, types) {
			client.Set(c.Ctx, key, "1", 10*time.Minute)
			return true
		}
		client.Set(c.Ctx, key, "0", 10*time.Minute)
	}
	if client.SetNX(c.Ctx, key+":ensure", "1", time.Hour).Val() && interactionActivate(c, d, kind, types) {
		client.Set(c.Ctx, key, "1", 10*time.Minute)
	}
	return false
}
