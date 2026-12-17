package state

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"errors"
	"math/rand/v2"
	"time"
)

const (
	quotaLeaseTTL      = 10 * time.Second
	quotaWaitLimit     = 2 * time.Second
	quotaReleaseScript = "if redis.call('GET',KEYS[1]) == ARGV[1] then return redis.call('DEL',KEYS[1]) end return 0"
)

var (
	errQuotaBusy      = errors.New("AST variable quota busy")
	errQuotaLeaseLost = errors.New("AST variable quota lease lost")
)

type quotaBatchKey struct {
	channelID string
	viewer    bool
	name      string
}

type quotaBatch struct {
	done     chan struct{}
	allowed  bool
	release  func(context.Context) error
	err      error
	writers  int
	released bool
}

func quotaKey(channelID string, viewer bool) string {
	scope := "channel"
	if viewer {
		scope = "viewer"
	}
	return "ast:quota:" + channelID + ":" + scope
}

func canSaveAstVariable(names []string, name string, viewer bool) bool {
	active := make(map[string]struct{}, len(names)+1)
	for _, existing := range names {
		active[existing] = struct{}{}
	}
	active[name] = struct{}{}
	limit := 3
	if viewer {
		limit = 1
	}
	return len(active) <= limit
}

func (s *store) saveFreeVariable(
	ctx context.Context,
	channelID string,
	viewer bool,
	name string,
	write func(context.Context) (bool, error),
) (bool, error) {
	if s == nil || s.cache == nil {
		return false, errors.New("ast state: cache repository is not configured")
	}
	key := quotaBatchKey{channelID: channelID, viewer: viewer, name: name}

	s.quotaMu.Lock()
	batch := s.pending[key]
	leader := false
	if batch == nil {
		batch = &quotaBatch{done: make(chan struct{})}
		s.pending[key] = batch
		leader = true
	}
	batch.writers++
	s.quotaMu.Unlock()

	if leader {
		allowed, release, err := s.checkQuota(ctx, channelID, viewer, name)
		s.quotaMu.Lock()
		batch.allowed = allowed
		batch.release = release
		batch.err = err
		if s.pending[key] == batch {
			delete(s.pending, key)
		}
		close(batch.done)
		s.quotaMu.Unlock()
	} else {
		select {
		case <-batch.done:
		case <-ctx.Done():
			s.finishQuotaWriter(batch, ctx)
			return false, ctx.Err()
		}
	}

	var saved bool
	var writeErr error
	if batch.err == nil && batch.allowed {
		saved, writeErr = write(ctx)
	}
	s.finishQuotaWriter(batch, ctx)
	if batch.err != nil {
		return false, batch.err
	}
	if writeErr != nil {
		return false, writeErr
	}
	return saved, nil
}

func (s *store) finishQuotaWriter(batch *quotaBatch, ctx context.Context) {
	var release func(context.Context) error
	s.quotaMu.Lock()
	if batch.writers > 0 {
		batch.writers--
	}
	if batch.writers == 0 && batch.release != nil && !batch.released {
		batch.released = true
		release = batch.release
		batch.release = nil
	}
	s.quotaMu.Unlock()
	if release != nil {
		releaseQuietly(ctx, release)
	}
}

func (s *store) checkQuota(ctx context.Context, channelID string, viewer bool, name string) (bool, func(context.Context) error, error) {
	key := quotaKey(channelID, viewer)
	token, err := newQuotaToken()
	if err != nil {
		return false, nil, err
	}
	if err := s.acquireQuotaLease(ctx, key, token); err != nil {
		return false, nil, err
	}
	release := func(releaseCtx context.Context) error {
		return s.cache.Eval(releaseCtx, quotaCaller, quotaReleaseScript, []string{key}, token)
	}
	names, err := s.repo.ActiveNames(ctx, channelID, viewer, name)
	if err != nil {
		releaseQuietly(ctx, release)
		return false, nil, err
	}
	allowed := canSaveAstVariable(names, name, viewer)
	if allowed {
		owner, found, getErr := s.cache.Get(ctx, quotaCaller, key)
		if getErr != nil {
			releaseQuietly(ctx, release)
			return false, nil, getErr
		}
		if !found || owner != token {
			releaseQuietly(ctx, release)
			return false, nil, errQuotaLeaseLost
		}
	}
	return allowed, release, nil
}

func (s *store) acquireQuotaLease(ctx context.Context, key, token string) error {
	deadline := s.clock.Now().Add(quotaWaitLimit)
	waited := time.Duration(0)
	for {
		acquired, err := s.cache.SetNX(ctx, quotaCaller, key, token, quotaLeaseTTL)
		if err != nil {
			return err
		}
		if acquired {
			return nil
		}
		if !s.clock.Now().Before(deadline) || waited >= quotaWaitLimit {
			return errQuotaBusy
		}
		delay := time.Duration(10+rand.IntN(20)) * time.Millisecond
		waited += delay
		if err := s.clock.Sleep(ctx, delay); err != nil {
			return err
		}
	}
}

func releaseQuietly(ctx context.Context, release func(context.Context) error) {
	if release == nil {
		return
	}
	releaseCtx, cancel := releaseContext(ctx)
	defer cancel()
	_ = release(releaseCtx)
}

func releaseContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
}

func newQuotaToken() (string, error) {
	var b [16]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], b[10:16])
	return string(out[:]), nil
}
