// Package fakes holds offline test doubles for the activity, analytics and
// stream-analytics packages: a controllable clock, an HTTP function, a
// recording logger and an Env built from them. No network, no databases.
package fakes

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
	"time"

	"dimacron/internal/core"
)

// Clock is a manual clock. Sleep records the duration and advances Now;
// After returns Ticks, which a test feeds.
type Clock struct {
	mu    sync.Mutex
	now   time.Time
	slept []time.Duration
	Ticks chan time.Time
}

func NewClock(now time.Time) *Clock { return &Clock{now: now, Ticks: make(chan time.Time)} }

func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *Clock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.slept = append(c.slept, d)
	c.now = c.now.Add(d)
	return nil
}

func (c *Clock) After(time.Duration) <-chan time.Time { return c.Ticks }

// Slept lists every Sleep duration in order.
func (c *Clock) Slept() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.slept...)
}

// HTTP answers each request with Respond and keeps the requests.
type HTTP struct {
	mu       sync.Mutex
	Respond  func(*http.Request) (*http.Response, error)
	requests []*http.Request
}

func (h *HTTP) Do(req *http.Request) (*http.Response, error) {
	h.mu.Lock()
	h.requests = append(h.requests, req)
	h.mu.Unlock()
	return h.Respond(req)
}

// Requests are the requests sent so far.
func (h *HTTP) Requests() []*http.Request {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*http.Request(nil), h.requests...)
}

// Response builds a response with a raw body.
func Response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewBufferString(body))}
}

// Entry is one log line.
type Entry struct {
	Level, Message string
	Fields         core.Fields
}

// Log records every line.
type Log struct {
	mu      sync.Mutex
	entries []Entry
}

func (l *Log) add(level, message string, fields core.Fields) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, Entry{level, message, fields})
}

func (l *Log) Info(message string, fields core.Fields)  { l.add("info", message, fields) }
func (l *Log) Warn(message string, fields core.Fields)  { l.add("warn", message, fields) }
func (l *Log) Error(message string, fields core.Fields) { l.add("error", message, fields) }

// Entries returns the lines logged at level ("" for all).
func (l *Log) Entries(level string) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Entry
	for _, e := range l.entries {
		if level == "" || e.Level == level {
			out = append(out, e)
		}
	}
	return out
}

// Env is an offline Env: no Mongo, no Redis (nil), the given fakes.
func Env(vars core.MapVars, clock *Clock, client *HTTP, log *Log, stdout io.Writer, args ...string) *core.Env {
	if vars == nil {
		vars = core.MapVars{}
	}
	return &core.Env{Args: args, Vars: vars, Clock: clock, HTTP: client, Log: log, Stdout: stdout}
}
