package redis

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

type doCall struct {
	ctx  context.Context
	args []interface{}
}

type evalCall struct {
	ctx    context.Context
	script string
	keys   []string
	args   []interface{}
}

type fakeLeaseClient struct {
	redis.UniversalClient

	doCalls   []doCall
	evalCalls []evalCall
	doReply   interface{}
	doErr     error
	evalReply interface{}
	evalErr   error
}

func (f *fakeLeaseClient) Do(ctx context.Context, args ...interface{}) *redis.Cmd {
	cp := append([]interface{}(nil), args...)
	f.doCalls = append(f.doCalls, doCall{ctx: ctx, args: cp})
	cmd := redis.NewCmd(ctx, args...)
	if f.doReply != nil {
		cmd.SetVal(f.doReply)
	}
	if f.doErr != nil {
		cmd.SetErr(f.doErr)
	}
	return cmd
}

func (f *fakeLeaseClient) Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd {
	f.evalCalls = append(f.evalCalls, evalCall{
		ctx:    ctx,
		script: script,
		keys:   append([]string(nil), keys...),
		args:   append([]interface{}(nil), args...),
	})
	cmdArgs := []interface{}{"eval", script, len(keys)}
	for _, key := range keys {
		cmdArgs = append(cmdArgs, key)
	}
	cmdArgs = append(cmdArgs, args...)
	cmd := redis.NewCmd(ctx, cmdArgs...)
	if f.evalReply != nil {
		cmd.SetVal(f.evalReply)
	}
	if f.evalErr != nil {
		cmd.SetErr(f.evalErr)
	}
	return cmd
}

func TestAcquireLeaseUsesSetNxPxAndOwnerToken(t *testing.T) {
	ctx := context.WithValue(context.Background(), struct{}{}, "value")
	fake := &fakeLeaseClient{doReply: "OK"}
	key := "worker:🔒:канал"
	token := "owner-😀-token"
	ok, err := AcquireLease(ctx, fake, key, token, 5*time.Second)
	if err != nil || !ok {
		t.Fatalf("AcquireLease = %v, %v; want true, nil", ok, err)
	}
	if len(fake.doCalls) != 1 {
		t.Fatalf("Do calls = %d, want 1", len(fake.doCalls))
	}
	call := fake.doCalls[0]
	if call.ctx != ctx {
		t.Fatal("context not passed through")
	}
	if len(call.args) != 6 {
		t.Fatalf("SET args = %#v, want 6 args", call.args)
	}
	want := []string{"SET", key, token, "NX", "PX"}
	for i, value := range want {
		if got, _ := call.args[i].(string); got != value {
			t.Fatalf("arg[%d] = %#v, want %q", i, call.args[i], value)
		}
	}
	if ms, ok := call.args[5].(int64); !ok || ms != 5000 {
		t.Fatalf("PX arg = %#v, want int64(5000)", call.args[5])
	}
}

func TestAcquireLeaseResults(t *testing.T) {
	if ok, err := AcquireLease(context.Background(), &fakeLeaseClient{doErr: redis.Nil}, "k", "t", time.Second); err != nil || ok {
		t.Fatalf("nil reply = %v, %v; want false, nil", ok, err)
	}
	boom := errors.New("io")
	if ok, err := AcquireLease(context.Background(), &fakeLeaseClient{doErr: boom}, "k", "t", time.Second); !errors.Is(err, boom) || ok {
		t.Fatalf("error reply = %v, %v; want false, boom", ok, err)
	}
	if ok, err := AcquireLease(context.Background(), &fakeLeaseClient{doReply: int64(1)}, "k", "t", time.Second); err == nil || ok || !strings.Contains(err.Error(), "unexpected SET reply") {
		t.Fatalf("unexpected reply = %v, %v", ok, err)
	}
	if ok, err := AcquireLease(context.Background(), &fakeLeaseClient{doReply: "ok"}, "k", "t", time.Second); err != nil || !ok {
		t.Fatalf("case-insensitive OK = %v, %v", ok, err)
	}
}

func TestAcquireLeaseRejectsBadInputs(t *testing.T) {
	ctx := context.Background()
	for _, ttl := range []time.Duration{0, -time.Second} {
		fake := &fakeLeaseClient{doReply: "OK"}
		if ok, err := AcquireLease(ctx, fake, "k", "t", ttl); err == nil || ok || len(fake.doCalls) != 0 {
			t.Fatalf("ttl %v: ok=%v err=%v calls=%d", ttl, ok, err, len(fake.doCalls))
		}
	}
	fake := &fakeLeaseClient{doReply: "OK"}
	if ok, err := AcquireLease(ctx, fake, "k", "t", time.Nanosecond); err != nil || !ok {
		t.Fatalf("sub-ms ttl failed: %v, %v", ok, err)
	}
	if ms, ok := fake.doCalls[0].args[5].(int64); !ok || ms != 1 {
		t.Fatalf("sub-ms PX = %#v, want 1", fake.doCalls[0].args[5])
	}
	if _, err := AcquireLease(ctx, nil, "k", "t", time.Second); err == nil {
		t.Fatal("expected nil client error")
	}
}

func TestRenewLeaseScriptResultsAndValidation(t *testing.T) {
	ctx := context.Background()
	fake := &fakeLeaseClient{evalReply: int64(1)}
	ok, err := RenewLease(ctx, fake, "lock:🎯", "token-😀", 1500*time.Millisecond)
	if err != nil || !ok {
		t.Fatalf("RenewLease = %v, %v; want true, nil", ok, err)
	}
	if len(fake.evalCalls) != 1 {
		t.Fatalf("Eval calls = %d, want 1", len(fake.evalCalls))
	}
	call := fake.evalCalls[0]
	if call.ctx != ctx {
		t.Fatal("context not passed through")
	}
	if call.script != renewLeaseScript {
		t.Fatalf("renew script = %q, want %q", call.script, renewLeaseScript)
	}
	if len(call.keys) != 1 || call.keys[0] != "lock:🎯" {
		t.Fatalf("renew keys = %#v", call.keys)
	}
	if len(call.args) != 2 || call.args[0] != "token-😀" {
		t.Fatalf("renew args = %#v", call.args)
	}
	if ms, ok := call.args[1].(int64); !ok || ms != 1500 {
		t.Fatalf("renew ms = %#v, want int64(1500)", call.args[1])
	}

	if ok, err := RenewLease(ctx, &fakeLeaseClient{evalReply: int64(0)}, "k", "t", time.Second); err != nil || ok {
		t.Fatalf("renew not owner = %v, %v; want false, nil", ok, err)
	}
	if ok, err := RenewLease(ctx, &fakeLeaseClient{evalErr: redis.Nil}, "k", "t", time.Second); err != nil || ok {
		t.Fatalf("renew nil = %v, %v; want false, nil", ok, err)
	}
	boom := errors.New("lua failed")
	if ok, err := RenewLease(ctx, &fakeLeaseClient{evalErr: boom}, "k", "t", time.Second); !errors.Is(err, boom) || ok {
		t.Fatalf("renew error = %v, %v", ok, err)
	}
	for _, ttl := range []time.Duration{0, -time.Second} {
		fake := &fakeLeaseClient{evalReply: int64(1)}
		if ok, err := RenewLease(ctx, fake, "k", "t", ttl); err == nil || ok || len(fake.evalCalls) != 0 {
			t.Fatalf("renew ttl %v: ok=%v err=%v calls=%d", ttl, ok, err, len(fake.evalCalls))
		}
	}
	if _, err := RenewLease(ctx, nil, "k", "t", time.Second); err == nil {
		t.Fatal("expected nil client error on renew")
	}
}

func TestReleaseLeaseScriptAndError(t *testing.T) {
	ctx := context.Background()
	fake := &fakeLeaseClient{evalReply: int64(1)}
	if err := ReleaseLease(ctx, fake, "lock:🔒", "token-😀"); err != nil {
		t.Fatalf("ReleaseLease error: %v", err)
	}
	if len(fake.evalCalls) != 1 {
		t.Fatalf("Eval calls = %d, want 1", len(fake.evalCalls))
	}
	call := fake.evalCalls[0]
	if call.ctx != ctx {
		t.Fatal("context not passed through")
	}
	if call.script != releaseLeaseScript {
		t.Fatalf("release script = %q, want %q", call.script, releaseLeaseScript)
	}
	if len(call.keys) != 1 || call.keys[0] != "lock:🔒" {
		t.Fatalf("release keys = %#v", call.keys)
	}
	if len(call.args) != 1 || call.args[0] != "token-😀" {
		t.Fatalf("release args = %#v", call.args)
	}
	boom := errors.New("lua failed")
	if err := ReleaseLease(ctx, &fakeLeaseClient{evalErr: boom}, "k", "t"); !errors.Is(err, boom) {
		t.Fatalf("release error = %v, want boom", err)
	}
	if err := ReleaseLease(ctx, nil, "k", "t"); err == nil {
		t.Fatal("expected nil client error on release")
	}
}
