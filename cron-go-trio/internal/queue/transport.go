package queue

import (
	"context"
	"errors"
	"strconv"
	"time"
)

// ErrLeaseLost means a fenced Redis operation found another owner on the
// worker lock (a script returned -1). The worker must stop consuming.
var ErrLeaseLost = errors.New("queue: worker no longer owns the queue lease")

// Lock is an owner-valued Redis lease (SET NX EX). Worker locks, channel
// locks and the follow-ledger daily lock all use it.
type Lock struct {
	Key   string
	Owner string
	TTL   time.Duration
	q     *Queue
}

// Lock returns a lease handle; it does not touch Redis.
func (q *Queue) Lock(key, owner string, ttl time.Duration) *Lock {
	return &Lock{Key: key, Owner: owner, TTL: ttl, q: q}
}

func (l *Lock) seconds() int64 {
	return max(1, int64(l.TTL/time.Second))
}

// Acquire sets the lock when free and reports whether this owner got it.
func (l *Lock) Acquire(ctx context.Context) (bool, error) {
	client, err := l.q.redis(ctx)
	if err != nil {
		return false, err
	}
	return client.SetNX(ctx, l.Key, l.Owner, time.Duration(l.seconds())*time.Second)
}

// Extend resets the TTL only while this owner holds the lock.
func (l *Lock) Extend(ctx context.Context) (bool, error) {
	client, err := l.q.redis(ctx)
	if err != nil {
		return false, err
	}
	reply, err := client.Eval(ctx, ExtendLock, []string{l.Key}, l.Owner, strconv.FormatInt(l.seconds(), 10))
	return replyInt(reply) == 1, err
}

// Release deletes the lock only while this owner holds it.
func (l *Lock) Release(ctx context.Context) (bool, error) {
	client, err := l.q.redis(ctx)
	if err != nil {
		return false, err
	}
	reply, err := client.Eval(ctx, ReleaseLock, []string{l.Key}, l.Owner)
	return replyInt(reply) == 1, err
}

// ForceRelease deletes the lock whoever holds it (the follow-ledger
// channel lock's unconditional release).
func (l *Lock) ForceRelease(ctx context.Context) error {
	client, err := l.q.redis(ctx)
	if err != nil {
		return err
	}
	return client.Del(ctx, l.Key)
}

// Transport moves raw payloads between a queue list, its processing list
// and its dead-letter list. Fenced operations run as one script that first
// checks Lease ownership and fail with ErrLeaseLost.
type Transport struct {
	QueueKey      string
	ProcessingKey string
	DeadLetterKey string
	Lease         *Lock
	q             *Queue
}

// Transport returns list operations for one queue. lease may be nil when
// only unfenced operations are used.
func (q *Queue) Transport(queueKey, processingKey, deadLetterKey string, lease *Lock) *Transport {
	return &Transport{QueueKey: queueKey, ProcessingKey: processingKey, DeadLetterKey: deadLetterKey, Lease: lease, q: q}
}

// Take blocks up to timeout for a payload and atomically moves it into the
// processing list (BLMOVE). Stream memory takes LEFT→RIGHT (newest
// first); clip recommendations take RIGHT→LEFT (oldest first).
func (t *Transport) Take(ctx context.Context, from, to Side, timeout time.Duration) (string, bool, error) {
	client, err := t.q.redis(ctx)
	if err != nil {
		return "", false, err
	}
	return client.BLMove(ctx, t.QueueKey, t.ProcessingKey, from, to, timeout)
}

// Pop blocks up to timeout and removes the newest payload (BLPOP on the
// LPUSH queue), the follow-ledger consumer's unacknowledged delivery.
func (t *Transport) Pop(ctx context.Context, timeout time.Duration) (string, bool, error) {
	client, err := t.q.redis(ctx)
	if err != nil {
		return "", false, err
	}
	return client.BLPop(ctx, t.QueueKey, timeout)
}

func (t *Transport) fenced(ctx context.Context, script *Script, keys []string, args ...string) (any, error) {
	if t.Lease == nil {
		return nil, errors.New("queue: fenced transport operation without a lease")
	}
	client, err := t.q.redis(ctx)
	if err != nil {
		return nil, err
	}
	reply, err := client.Eval(ctx, script, append([]string{t.Lease.Key}, keys...), append([]string{t.Lease.Owner}, args...)...)
	if err != nil {
		return nil, err
	}
	if reply, ok := reply.(int64); ok && reply == -1 {
		return nil, ErrLeaseLost
	}
	return reply, nil
}

// Acknowledge removes raw from the processing list and deletes alsoDelete
// keys when it was there. It returns the number removed.
func (t *Transport) Acknowledge(ctx context.Context, raw string, alsoDelete ...string) (int64, error) {
	reply, err := t.fenced(ctx, AcknowledgeClaim, append([]string{t.ProcessingKey}, alsoDelete...), raw)
	return replyInt(reply), err
}

// Requeue pushes replacement to the head of the queue and removes raw from
// processing, only if raw is still there. Use replacement == raw to put
// an unprocessed delivery back (adoption failed before any effect).
func (t *Transport) Requeue(ctx context.Context, raw, replacement string) (bool, error) {
	reply, err := t.fenced(ctx, RequeueClaim, []string{t.ProcessingKey, t.QueueKey}, raw, replacement)
	return replyInt(reply) > 0, err
}

// DeadLetter appends payload to the dead-letter list and removes raw from
// processing, only if raw is still there. Use it for payloads without a
// durable intent (malformed or unsupported); durable jobs use Queue.Dead
// plus MirrorDeadLetter and Acknowledge.
func (t *Transport) DeadLetter(ctx context.Context, raw, payload string, alsoDelete ...string) (bool, error) {
	reply, err := t.fenced(ctx, DeadLetterClaim, append([]string{t.ProcessingKey, t.DeadLetterKey}, alsoDelete...), raw, payload)
	return replyInt(reply) == 1, err
}

// RecoverOne moves the oldest interrupted delivery from processing back to
// the queue head (RPOPLPUSH) under the lease.
func (t *Transport) RecoverOne(ctx context.Context) (bool, error) {
	reply, err := t.fenced(ctx, RecoverClaim, []string{t.ProcessingKey, t.QueueKey})
	if err != nil {
		return false, err
	}
	_, moved := reply.(string)
	return moved, nil
}

// RecoverInterrupted runs RecoverOne up to limit times and returns how
// many deliveries went back to the queue. Call it at startup and between
// jobs; limit reached means more may remain.
func (t *Transport) RecoverInterrupted(ctx context.Context, limit int) (int, error) {
	moved := 0
	for moved < limit {
		ok, err := t.RecoverOne(ctx)
		if err != nil || !ok {
			return moved, err
		}
		moved++
	}
	return moved, nil
}

// MoveBack is the unfenced RPOPLPUSH processing→queue the stream-memory
// worker runs between jobs while it holds its lock.
func (t *Transport) MoveBack(ctx context.Context, limit int) (int, error) {
	client, err := t.q.redis(ctx)
	if err != nil {
		return 0, err
	}
	moved := 0
	for moved < limit {
		_, ok, err := client.RPopLPush(ctx, t.ProcessingKey, t.QueueKey)
		if err != nil || !ok {
			return moved, err
		}
		moved++
	}
	return moved, nil
}

// Remove is the unfenced LREM of one raw delivery from processing.
func (t *Transport) Remove(ctx context.Context, raw string) (int64, error) {
	client, err := t.q.redis(ctx)
	if err != nil {
		return 0, err
	}
	return client.LRem(ctx, t.ProcessingKey, 1, raw)
}

// PushBack appends payload to the queue tail (RPUSH), the follow-ledger
// requeue when a channel lock is busy.
func (t *Transport) PushBack(ctx context.Context, payload string) error {
	client, err := t.q.redis(ctx)
	if err != nil {
		return err
	}
	return client.RPush(ctx, t.QueueKey, payload)
}

// MirrorDeadLetter appends payload to the dead-letter list (RPUSH). For
// durable jobs Mongo is authoritative and this operator view is best
// effort: log a failure, do not fail the job.
func (t *Transport) MirrorDeadLetter(ctx context.Context, payload string) error {
	client, err := t.q.redis(ctx)
	if err != nil {
		return err
	}
	return client.RPush(ctx, t.DeadLetterKey, payload)
}
