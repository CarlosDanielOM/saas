package core

import (
	"context"
	"errors"
	"time"
)

// WorkerQueue keys come only from the static registry.
type WorkerQueue struct {
	DueSets                   []string
	Documents                 func(time.Time) []QueueCount
	Pending, Processing, Dead string
	Tail                      bool
}

// One read-only sample on the exporter's connection. No queue scan, writes or
// payloads in the reply. A malformed or oversized head still has a depth.
// This measures age at the oldest insertion end, not the age of deferred jobs.
const queueSample = `
local pending=redis.call('LLEN',KEYS[1])
local dead=redis.call('LLEN',KEYS[2])
local active=-1
if #KEYS==3 then active=redis.call('LLEN',KEYS[3]) end
local stamp=''
if pending>0 then
 local head=redis.call('LINDEX',KEYS[1],ARGV[1])
 if head and #head<=16384 then
  local ok,row=pcall(cjson.decode,head)
  if ok and type(row)=='table' then
   local at=row.enqueuedAt or row.requestedAt
   if type(at)=='string' and #at<=40 then stamp=at end
  end
 end
end
return {pending,active,dead,stamp}`

// Deadline queues are sorted sets. Count only ready work and return the
// oldest overdue interval. No members or channel names leave Redis.
const dueSample = `
local n,age=0,-1
for _,k in ipairs(KEYS) do
 local count=redis.call('ZCOUNT',k,'0',ARGV[1])
 if count>0 then
  n=n+count
  local first=redis.call('ZRANGEBYSCORE',k,'0',ARGV[1],'WITHSCORES','LIMIT',0,1)
  age=math.max(age,tonumber(ARGV[1])-tonumber(first[2]))
 end
end
return {n,-1,-1,age}`

func (s *workerStats) probeQueue() {
	q := s.queue
	if (q.Pending == "" && len(q.DueSets) == 0) || s.consumer {
		return
	}
	sender := &s.t.sender
	sender.mu.Lock()
	defer sender.mu.Unlock()
	// Use the very same connection as the imminent flush.
	if sender.closed || sender.prepare(s.t.env) != nil {
		return
	}
	keys := []string{q.Pending, q.Dead}
	if q.Processing != "" {
		keys = append(keys, q.Processing)
	}
	script, index := queueSample, int64(0)
	if q.Tail {
		index = -1
	}
	if len(q.DueSets) > 0 {
		script, keys, index = dueSample, q.DueSets, s.t.env.Clock.Now().UnixMilli()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	values, err := sender.client.Eval(ctx, script, keys, index).Slice()
	if err != nil || len(values) != 4 {
		s.record("probe_errors", 1, errors.New("queue unavailable"))
		return
	}
	for i, label := range []string{"pending", "processing", "dead"} {
		if n, ok := values[i].(int64); ok && n >= 0 {
			s.record(label, float64(n), nil)
		}
	}
	if age, ok := values[3].(int64); ok && age >= 0 {
		s.record("oldest_ms", float64(age), nil)
	}
	if raw, ok := values[3].(string); ok {
		if at, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			s.record("oldest_ms", max(0, milliseconds(s.t.env.Clock.Now().Sub(at))), nil)
		}
	}
}
