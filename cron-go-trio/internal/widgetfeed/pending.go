package widgetfeed

import (
	"context"
	"sync"

	"dimacron/internal/doc"
)

type pendingKey struct{}

// WithPending scopes asynchronous refreshes to one consumer. Call the
// returned closer after its final delivery and before closing Redis.
func WithPending(ctx context.Context) (context.Context, func(context.Context) error) {
	p := &Pending{}
	return context.WithValue(ctx, pendingKey{}, p), p.Close
}

// Pending belongs to one worker. The zero value is ready to use.
type Pending struct {
	mu     sync.Mutex
	active map[<-chan struct{}]context.CancelFunc
	closed bool
	done   chan struct{}
}

// Send snapshots the payload and registers the attempt before returning.
// Failed or ambiguous publishes are never retried.
func (p *Pending) Send(ctx context.Context, publish Publish, payload any) {
	message, err := doc.MarshalString(payload)
	if err != nil || publish == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	if p.active == nil {
		p.active = make(map[<-chan struct{}]context.CancelFunc)
	}
	send, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	p.active[send.Done()] = cancel
	p.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			p.mu.Lock()
			delete(p.active, send.Done())
			if p.closed && len(p.active) == 0 {
				close(p.done)
			}
			p.mu.Unlock()
		}()
		_ = publish(send, Channel, message)
	}()
}

// Close stops admission and drains all attempts under one deadline, even
// when a transport is stuck. A shorter shutdown budget cancels pending I/O.
func (p *Pending) Close(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	if len(p.active) == 0 {
		p.mu.Unlock()
		return nil
	}
	if p.done == nil {
		p.done = make(chan struct{})
	}
	done := p.done
	p.mu.Unlock()

	wait, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	select {
	case <-done:
		return nil
	case <-wait.Done():
		p.mu.Lock()
		for _, stop := range p.active {
			stop()
		}
		p.mu.Unlock()
		return wait.Err()
	}
}
