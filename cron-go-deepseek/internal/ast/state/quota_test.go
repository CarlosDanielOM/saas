package state

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCanSaveAstVariable(t *testing.T) {
	tests := []struct {
		names  []string
		name   string
		viewer bool
		want   bool
	}{
		{[]string{"a", "b", "b"}, "c", false, true},
		{[]string{"a", "b", "c"}, "a", false, true},
		{[]string{"a", "b", "c"}, "d", false, false},
		{[]string{"checkin", "checkin"}, "checkin", true, true},
		{[]string{"checkin"}, "score", true, false},
		{[]string{"a", "b"}, "a", true, false},
		{[]string{"a", "b", "c", "d"}, "b", false, false},
	}
	for _, tt := range tests {
		if got := canSaveAstVariable(tt.names, tt.name, tt.viewer); got != tt.want {
			t.Fatalf("canSaveAstVariable(%v, %q, %v) = %v, want %v", tt.names, tt.name, tt.viewer, got, tt.want)
		}
	}
}

func TestFreeVariableQuotaLeaseAndRelease(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	cache := newFakeCache()
	clock := newFakeClock()
	st := newStore(nil, repo, cache, nil, clock)
	key := VariableKey{ChannelID: "ch", Name: "shield"}

	repo.writeHook = func(ctx context.Context, call writeCall) (bool, error) {
		viewer := call.userID != ""
		leaseKey := quotaKey("ch", viewer)
		token, ok := cache.value(leaseKey)
		if !ok || token == "" || (!viewer && call.value != "ñandú 😀") || (viewer && call.value != "7") {
			return false, errors.New("lease missing during write")
		}
		return true, nil
	}

	ok, err := st.SaveVariable(ctx, key, "ñandú 😀", PlanFree)
	if err != nil || !ok {
		t.Fatalf("SaveVariable(free) = %v, %v", ok, err)
	}
	if len(repo.activeCalls) != 1 || repo.activeCalls[0].channelID != "ch" || repo.activeCalls[0].viewer || repo.activeCalls[0].name != "shield" {
		t.Fatalf("activeNames calls = %+v", repo.activeCalls)
	}
	if len(repo.writeCalls) != 1 || !repo.writeCalls[0].tightTimeout {
		t.Fatalf("free write call = %+v", repo.writeCalls)
	}
	setnx := cache.callsOf("setnx")
	if len(setnx) != 1 {
		t.Fatalf("setnx calls = %d", len(setnx))
	}
	if setnx[0].caller != quotaCaller || setnx[0].key != "ast:quota:ch:channel" || setnx[0].ttl != 10*time.Second {
		t.Fatalf("quota setnx call = %+v", setnx[0])
	}
	if len(setnx[0].value) != 36 || setnx[0].value[8] != '-' || setnx[0].value[13] != '-' || setnx[0].value[18] != '-' || setnx[0].value[23] != '-' {
		t.Fatalf("quota token = %q", setnx[0].value)
	}
	evals := cache.evals()
	if len(evals) != 1 {
		t.Fatalf("release evals = %d", len(evals))
	}
	if evals[0].caller != quotaCaller || evals[0].script != quotaReleaseScript ||
		len(evals[0].keys) != 1 || evals[0].keys[0] != "ast:quota:ch:channel" ||
		len(evals[0].args) != 1 || evals[0].args[0] != setnx[0].value {
		t.Fatalf("release eval = %+v", evals[0])
	}
	if _, exists := cache.value("ast:quota:ch:channel"); exists {
		t.Fatal("quota lease was not released")
	}
	if _, exists := cache.value(quotaKey("ch", false)); exists {
		t.Fatal("quota lease key still exists")
	}

	viewerKey := VariableKey{ChannelID: "ch", UserID: "101", Name: "score"}
	if ok, err := st.SaveVariable(ctx, viewerKey, "7", PlanFree); err != nil || !ok {
		t.Fatalf("SaveVariable(viewer free) = %v, %v", ok, err)
	}
	if len(repo.activeCalls) != 2 || !repo.activeCalls[1].viewer || repo.activeCalls[1].name != "score" {
		t.Fatalf("viewer activeNames call = %+v", repo.activeCalls)
	}
	viewerSetnx := cache.callsOf("setnx")
	if len(viewerSetnx) != 2 || viewerSetnx[1].key != "ast:quota:ch:viewer" {
		t.Fatalf("viewer quota key = %+v", viewerSetnx)
	}
}

func TestFreeVariableReleaseErrorStillSucceeds(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	cache := newFakeCache()
	st := newStore(nil, repo, cache, nil, newFakeClock())
	cache.evalErr = errors.New("release failed")

	ok, err := st.SaveVariable(ctx, VariableKey{ChannelID: "ch", Name: "score"}, "1", PlanFree)
	if err != nil || !ok {
		t.Fatalf("SaveVariable with release error = %v, %v", ok, err)
	}
	if len(repo.writeCalls) != 1 || len(cache.evals()) != 1 {
		t.Fatalf("unexpected write/release calls")
	}
}

func TestFreeVariableQuotaDenied(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	cache := newFakeCache()
	st := newStore(nil, repo, cache, nil, newFakeClock())
	repo.activeNames = []string{"a", "b", "c"}

	ok, err := st.SaveVariable(ctx, VariableKey{ChannelID: "ch", Name: "d"}, "4", PlanFree)
	if err != nil || ok {
		t.Fatalf("SaveVariable(channel denied) = %v, %v", ok, err)
	}
	if len(repo.writeCalls) != 0 {
		t.Fatalf("denied channel write calls = %d", len(repo.writeCalls))
	}
	if len(cache.callsOf("get")) != 0 {
		t.Fatalf("denied write verified lease")
	}
	if _, exists := cache.value(quotaKey("ch", false)); exists {
		t.Fatal("denied channel lease was not released")
	}

	repo.activeNames = nil
	if ok, err := st.SaveVariable(ctx, VariableKey{ChannelID: "ch", Name: "a"}, "9", PlanFree); err != nil || !ok {
		t.Fatalf("SaveVariable(existing name) = %v, %v", ok, err)
	}

	repo.activeNames = []string{"other"}
	repo.writeCalls = nil
	ok, err = st.SaveVariable(ctx, VariableKey{ChannelID: "ch", UserID: "101", Name: "score"}, "3", PlanFree)
	if err != nil || ok {
		t.Fatalf("SaveVariable(viewer denied) = %v, %v", ok, err)
	}
	if len(repo.writeCalls) != 0 {
		t.Fatalf("denied viewer write calls = %d", len(repo.writeCalls))
	}
	if _, exists := cache.value(quotaKey("ch", true)); exists {
		t.Fatal("denied viewer lease was not released")
	}
}

func TestFreeVariableQuotaBusy(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	cache := newFakeCache()
	clock := newFakeClock()
	st := newStore(nil, repo, cache, nil, clock)
	leaseKey := quotaKey("busy", true)
	cache.setData(leaseKey, "held")

	ok, err := st.SaveVariable(ctx, VariableKey{ChannelID: "busy", UserID: "101", Name: "score"}, "1", PlanFree)
	if ok || !errors.Is(err, errQuotaBusy) || err.Error() != "AST variable quota busy" {
		t.Fatalf("SaveVariable(busy) = %v, %v", ok, err)
	}
	if len(repo.activeCalls) != 0 || len(repo.writeCalls) != 0 || len(cache.evals()) != 0 {
		t.Fatalf("busy quota reached repo or release")
	}
	if got, exists := cache.value(leaseKey); !exists || got != "held" {
		t.Fatalf("foreign lease changed = %q, %v", got, exists)
	}
	if attempts := len(cache.callsOf("setnx")); attempts < 2 {
		t.Fatalf("quota busy attempts = %d", attempts)
	}
	if clock.sleepCount() < 1 {
		t.Fatal("quota busy did not sleep between attempts")
	}
	clock.mu.Lock()
	for _, delay := range clock.slept {
		if delay < 10*time.Millisecond || delay >= 30*time.Millisecond {
			clock.mu.Unlock()
			t.Fatalf("quota retry delay = %s", delay)
		}
	}
	clock.mu.Unlock()
}

func TestFreeVariableLeaseLostAndQuotaFailures(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	cache := newFakeCache()
	st := newStore(nil, repo, cache, nil, newFakeClock())
	leaseKey := quotaKey("ch", false)
	cache.afterSetNX = func(key, value string) {
		cache.setData(key, "other-owner")
	}

	ok, err := st.SaveVariable(ctx, VariableKey{ChannelID: "ch", Name: "score"}, "1", PlanFree)
	if ok || !errors.Is(err, errQuotaLeaseLost) || err.Error() != "AST variable quota lease lost" {
		t.Fatalf("SaveVariable(lost lease) = %v, %v", ok, err)
	}
	if got, exists := cache.value(leaseKey); !exists || got != "other-owner" {
		t.Fatalf("lost lease overwrote other owner: %q, %v", got, exists)
	}
	if len(repo.writeCalls) != 0 {
		t.Fatalf("lost lease wrote variable")
	}
	evals := cache.evals()
	if len(evals) != 1 || evals[0].args[0] == "other-owner" {
		t.Fatalf("lost lease release = %+v", evals)
	}

	repo = newFakeRepo()
	cache = newFakeCache()
	st = newStore(nil, repo, cache, nil, newFakeClock())
	repo.activeErr = errors.New("active names failed")
	ok, err = st.SaveVariable(ctx, VariableKey{ChannelID: "ch", Name: "score"}, "1", PlanFree)
	if ok || !errors.Is(err, repo.activeErr) {
		t.Fatalf("SaveVariable(active error) = %v, %v", ok, err)
	}
	if _, exists := cache.value(leaseKey); exists {
		t.Fatal("active names error did not release lease")
	}
	if len(repo.writeCalls) != 0 {
		t.Fatal("active names error still wrote variable")
	}

	repo = newFakeRepo()
	cache = newFakeCache()
	st = newStore(nil, repo, cache, nil, newFakeClock())
	cache.getErr = errors.New("lease read failed")
	ok, err = st.SaveVariable(ctx, VariableKey{ChannelID: "ch", Name: "score"}, "1", PlanFree)
	if ok || !errors.Is(err, cache.getErr) {
		t.Fatalf("SaveVariable(lease read error) = %v, %v", ok, err)
	}
	if _, exists := cache.value(leaseKey); exists {
		t.Fatal("lease read error did not release lease")
	}

	repo = newFakeRepo()
	cache = newFakeCache()
	st = newStore(nil, repo, cache, nil, newFakeClock())
	cache.setNXErr = errors.New("setnx failed")
	ok, err = st.SaveVariable(ctx, VariableKey{ChannelID: "ch", Name: "score"}, "1", PlanFree)
	if ok || !errors.Is(err, cache.setNXErr) {
		t.Fatalf("SaveVariable(setnx error) = %v, %v", ok, err)
	}
	if len(repo.activeCalls) != 0 || len(cache.evals()) != 0 {
		t.Fatal("setnx error reached quota check or release")
	}

	repo = newFakeRepo()
	cache = newFakeCache()
	st = newStore(nil, repo, cache, nil, newFakeClock())
	writeErr := errors.New("free write failed")
	repo.writeResults = []fakeWriteResult{{matched: false, err: writeErr}}
	ok, err = st.SaveVariable(ctx, VariableKey{ChannelID: "ch", Name: "score"}, "1", PlanFree)
	if ok || !errors.Is(err, writeErr) {
		t.Fatalf("SaveVariable(free write error) = %v, %v", ok, err)
	}
	if _, exists := cache.value(leaseKey); exists {
		t.Fatal("free write error did not release lease")
	}
}

func TestFreeVariableUnknownPlanUsesQuota(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	cache := newFakeCache()
	st := newStore(nil, repo, cache, nil, newFakeClock())

	ok, err := st.SaveVariable(ctx, VariableKey{ChannelID: "ch", Name: "score"}, "1", Plan("custom"))
	if err != nil || !ok {
		t.Fatalf("SaveVariable(unknown plan) = %v, %v", ok, err)
	}
	if len(cache.callsOf("setnx")) != 1 {
		t.Fatalf("unknown plan did not use free quota")
	}
}

func TestFreeVariableConcurrentBatchSharesLease(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	cache := newFakeCache()
	clock := newFakeClock()
	st := newStore(nil, repo, cache, nil, clock)
	key := VariableKey{ChannelID: "batch", UserID: "101", Name: "score"}

	activeEntered := make(chan struct{})
	allowActive := make(chan struct{})
	var activeOnce sync.Once
	var allowOnce sync.Once
	allow := func() { allowOnce.Do(func() { close(allowActive) }) }
	defer allow()
	repo.activeHook = func(ctx context.Context, _ string, _ bool, _ string) error {
		activeOnce.Do(func() { close(activeEntered) })
		select {
		case <-allowActive:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	writeEntered := make(chan struct{}, 2)
	releaseWrites := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseWrites) }) }
	defer release()
	repo.writeHook = func(ctx context.Context, call writeCall) (bool, error) {
		writeEntered <- struct{}{}
		select {
		case <-releaseWrites:
			return true, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}

	type result struct {
		ok  bool
		err error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	start := func() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := st.SaveVariable(ctx, key, "1", PlanFree)
			results <- result{ok: ok, err: err}
		}()
	}

	start()
	<-activeEntered
	start()
	batchKey := quotaBatchKey{channelID: "batch", viewer: true, name: "score"}
	joined := false
	for i := 0; i < 1_000_000; i++ {
		st.quotaMu.Lock()
		batch := st.pending[batchKey]
		writers := 0
		if batch != nil {
			writers = batch.writers
		}
		st.quotaMu.Unlock()
		if writers >= 2 {
			joined = true
			break
		}
		runtime.Gosched()
	}
	if !joined {
		allow()
		release()
		wg.Wait()
		t.Fatal("second writer did not join quota batch")
	}
	allow()

	for i := 0; i < 2; i++ {
		<-writeEntered
	}
	leaseKey := quotaKey("batch", true)
	if token, exists := cache.value(leaseKey); !exists || token == "" {
		t.Fatal("lease released before writers settled")
	}
	if len(cache.evals()) != 0 {
		t.Fatal("lease release script ran before writers settled")
	}
	if len(repo.activeCalls) != 1 {
		t.Fatalf("concurrent writers performed %d active-name checks", len(repo.activeCalls))
	}
	if len(cache.callsOf("setnx")) != 1 {
		t.Fatalf("concurrent writers acquired %d leases", len(cache.callsOf("setnx")))
	}

	release()
	wg.Wait()
	close(results)
	for res := range results {
		if res.err != nil || !res.ok {
			t.Fatalf("concurrent save result = %v, %v", res.ok, res.err)
		}
	}
	if len(repo.writeCalls) != 2 {
		t.Fatalf("concurrent writes = %d", len(repo.writeCalls))
	}
	if len(cache.evals()) != 1 {
		t.Fatalf("concurrent releases = %d", len(cache.evals()))
	}
	if _, exists := cache.value(leaseKey); exists {
		t.Fatal("lease remains after all writers settled")
	}
}

func TestFreeVariableFailingWriterDoesNotReleaseAnotherLease(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	cache := newFakeCache()
	clock := newFakeClock()
	st := newStore(nil, repo, cache, nil, clock)
	key := VariableKey{ChannelID: "batch", UserID: "101", Name: "score"}
	leaseKey := quotaKey("batch", true)

	activeEntered := make(chan struct{})
	allowActive := make(chan struct{})
	var activeOnce sync.Once
	var allowOnce sync.Once
	allow := func() { allowOnce.Do(func() { close(allowActive) }) }
	defer allow()
	repo.activeHook = func(ctx context.Context, _ string, _ bool, _ string) error {
		activeOnce.Do(func() { close(activeEntered) })
		select {
		case <-allowActive:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	firstDone := make(chan struct{})
	secondGate := make(chan struct{})
	var secondOnce sync.Once
	releaseSecond := func() { secondOnce.Do(func() { close(secondGate) }) }
	defer releaseSecond()
	var writeCount atomic.Int32
	writeStarted := make(chan struct{}, 2)
	testFailure := errors.New("test failure")
	repo.writeHook = func(ctx context.Context, call writeCall) (bool, error) {
		n := writeCount.Add(1)
		writeStarted <- struct{}{}
		if n == 1 {
			close(firstDone)
			return false, testFailure
		}
		select {
		case <-secondGate:
			return true, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}

	type result struct {
		ok  bool
		err error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	start := func() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := st.SaveVariable(ctx, key, "1", PlanFree)
			results <- result{ok: ok, err: err}
		}()
	}

	start()
	<-activeEntered
	start()
	batchKey := quotaBatchKey{channelID: "batch", viewer: true, name: "score"}
	joined := false
	for i := 0; i < 1_000_000; i++ {
		st.quotaMu.Lock()
		batch := st.pending[batchKey]
		writers := 0
		if batch != nil {
			writers = batch.writers
		}
		st.quotaMu.Unlock()
		if writers >= 2 {
			joined = true
			break
		}
		runtime.Gosched()
	}
	if !joined {
		allow()
		releaseSecond()
		wg.Wait()
		t.Fatal("second writer did not join quota batch")
	}
	allow()

	<-writeStarted
	<-firstDone
	first := <-results
	if first.ok || !errors.Is(first.err, testFailure) {
		t.Fatalf("failing writer result = %v, %v", first.ok, first.err)
	}
	<-writeStarted
	if token, exists := cache.value(leaseKey); !exists || token == "" {
		t.Fatal("failing writer released another writer's lease")
	}
	if len(cache.evals()) != 0 {
		t.Fatal("failing writer ran release script while another writer was active")
	}

	releaseSecond()
	wg.Wait()
	close(results)
	second := <-results
	if second.err != nil || !second.ok {
		t.Fatalf("remaining writer result = %v, %v", second.ok, second.err)
	}
	if len(cache.evals()) != 1 {
		t.Fatalf("release count = %d", len(cache.evals()))
	}
	if _, exists := cache.value(leaseKey); exists {
		t.Fatal("lease remains after final writer settled")
	}
}
