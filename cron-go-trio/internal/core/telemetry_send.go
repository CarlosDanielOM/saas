package core

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const enqueueTelemetry = `local n=redis.call('LPUSH',KEYS[1],ARGV[1])
local dropped=math.max(0,n-100)
redis.call('LTRIM',KEYS[1],0,99)
if dropped>0 then redis.call('INCRBY',KEYS[2],dropped) end
redis.call('EXPIRE',KEYS[1],3600)
return dropped`

// TelemetryClient is the subset of a Redis client used by the inbox writer.
type TelemetryClient interface {
	Eval(context.Context, string, []string, ...any) *redis.Cmd
	Close() error
}

type telemetrySender struct {
	mu     sync.Mutex
	client TelemetryClient
	closed bool
}

func (s *telemetrySender) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.disconnect()
}

func (s *telemetrySender) disconnect() {
	if s.client != nil {
		_ = s.client.Close()
		s.client = nil
	}
}

// Keep telemetry independent of the worker pool. A failed send is counted
// as loss, never retried or returned as a business failure.
func (s *telemetrySender) prepare(env *Env) error {
	if s.client == nil {
		opts, err := RedisOptions(env.Vars)
		if err != nil {
			return err
		}
		opts.DialTimeout = time.Second
		opts.PoolSize = 1
		if env.NewTelemetryClient != nil {
			s.client = env.NewTelemetryClient(opts)
		} else {
			s.client = redis.NewClient(opts)
		}
	}
	return nil
}

func (s *telemetrySender) send(ctx context.Context, env *Env, payload []byte) error {
	if err := s.prepare(env); err != nil {
		return err
	}
	err := s.client.Eval(ctx, enqueueTelemetry, []string{"observability:v1:inbox", "observability:v1:overflow"}, payload).Err()
	if err != nil {
		s.disconnect()
	}
	return err
}

func (t *telemetry) Flush(ctx context.Context) error {
	if !t.active.Load() {
		return nil
	}
	t.sender.mu.Lock()
	defer t.sender.mu.Unlock()
	if t.sender.closed {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
	defer cancel()
	t.drain(func(payload []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return t.sender.send(ctx, t.env, payload)
	})
	return nil
}

func (t *telemetry) drain(send func([]byte) error) {
	t.mu.Lock()
	rows := make([]*metric, 0, len(t.rows))
	for _, row := range t.rows {
		rows = append(rows, row)
	}
	clear(t.rows)
	spans, logs := t.spans, t.logs
	t.spans, t.logs = nil, nil
	t.mu.Unlock()
	if spans == nil {
		spans = []Fields{}
	}
	if logs == nil {
		logs = []Fields{}
	}

	for len(rows)+len(spans)+len(logs) > 0 {
		n, m, l := min(100, len(rows)), min(50, len(spans)), min(25, len(logs))
		payload, err := json.Marshal(Fields{
			"version": 1, "id": uuid(), "service": "cron", "instance": t.instance,
			"at": t.env.Clock.Now().UnixMilli(), "metrics": rows[:n], "spans": spans[:m], "logs": logs[:l],
		})
		if err != nil || len(payload) > 256000 {
			t.dropped.Add(1)
		} else if send(payload) != nil {
			lost := len(spans) + len(logs)
			for _, r := range rows {
				lost += r.Count
			}
			t.dropped.Add(uint64(lost))
			return
		}
		rows, spans, logs = rows[n:], spans[m:], logs[l:]
	}
}
