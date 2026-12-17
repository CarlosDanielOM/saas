package temporaryroles

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
	"dimacron/internal/roles"
)

func TestConfigContractLiterals(t *testing.T) {
	if workerName != "temporary-roles" || prefix != "temporary_roles" {
		t.Fatalf("identity = %q %q", workerName, prefix)
	}
	if mongoCaller != "TemporaryRolesWorker" || cacheCaller != "TemporaryRolesWorker" || logWorker != "temporary_roles" {
		t.Fatalf("callers = %q %q %q", mongoCaller, cacheCaller, logWorker)
	}
	if vipCollection != "vips" || temporaryModCollection != "temporary_moderators" {
		t.Fatalf("collections = %q %q", vipCollection, temporaryModCollection)
	}
	if defaultLockKey != "worker:temporary-roles:lock" {
		t.Fatalf("lock key = %q", defaultLockKey)
	}
}

type fakeActivityRecorder struct {
	inputs []ast.ActivityInput
}

func (r *fakeActivityRecorder) Record(_ context.Context, input ast.ActivityInput) error {
	r.inputs = append(r.inputs, input)
	return nil
}

func TestActivityAdapterBuildsBotMessageRowInput(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	recorder := &fakeActivityRecorder{}
	adapter := activityAdapter{
		recorder: recorder,
		env:      &platform.Env{Clock: &fixedJobClock{now: now}},
	}
	text := "2 users were removed from VIP — ñandú 😀"
	adapter.RecordBotMessage(context.Background(), roles.BotMessageActivity{
		ChannelID:   "chan-1",
		Text:        text,
		Origin:      "system",
		Outcome:     "ok",
		MessageID:   "msg-1",
		DurationMs:  42,
		HasDuration: true,
	})
	if len(recorder.inputs) != 1 {
		t.Fatalf("inputs = %+v", recorder.inputs)
	}
	input := recorder.inputs[0]
	if input.Kind != "bot_message" || input.Name != "system" || input.ChannelID != "chan-1" ||
		input.Outcome != "ok" || input.Reason != "" || input.Text != text ||
		input.Ref != "msg-1" || input.DurationMs != 42 || input.Service != "cron" ||
		!input.At.Equal(now) {
		t.Fatalf("input = %+v", input)
	}
	if input.Data["origin"] != "system" || input.Data["messageId"] != "msg-1" {
		t.Fatalf("data = %+v", input.Data)
	}
}

func TestRedisCacheAdapterRejectsMissingClient(t *testing.T) {
	adapter := newRedisCacheAdapter(nil)
	if _, _, err := adapter.Get(context.Background(), "key"); err == nil {
		t.Fatalf("Get should error without a client")
	}
	if err := adapter.Set(context.Background(), "key", "value", time.Second); err == nil {
		t.Fatalf("Set should error without a client")
	}
}

type fixedJobClock struct {
	now time.Time
}

func (c *fixedJobClock) Now() time.Time { return c.now }

func (c *fixedJobClock) After(d time.Duration) <-chan time.Time {
	return make(chan time.Time)
}

func (c *fixedJobClock) Sleep(context.Context, time.Duration) error { return nil }
