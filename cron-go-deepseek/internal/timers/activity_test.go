package timers

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/ast"
)

type capturingActivityRecorder struct {
	inputs []ast.ActivityInput
	err    error
	panics bool
}

func (r *capturingActivityRecorder) Record(_ context.Context, input ast.ActivityInput) error {
	if r.panics {
		panic("activity recorder exploded")
	}
	r.inputs = append(r.inputs, input)
	return r.err
}

func TestTimerCommandActivityMatchesCommandRowContract(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	input := TimerCommandActivity(TimerActivity{
		ChannelID:  "canal-ñ",
		Name:       "Hidratación😀",
		Trigger:    "timer",
		Func:       "timer",
		Key:        "timer-1",
		Outcome:    "failed",
		Reason:     "send_failed",
		Error:      "Twitch rechazó ñ😀",
		DurationMs: 125,
	})
	if input.Kind != "command" || input.Name != "Hidratación😀" || input.ChannelID != "canal-ñ" {
		t.Fatalf("input identity = %+v", input)
	}
	if input.Outcome != "failed" || input.Reason != "send_failed" || input.DurationMs != 125 {
		t.Fatalf("input outcome = %+v", input)
	}
	if input.Service != "cron" || input.Actor != (ast.Actor{}) || input.Text != "" || input.Ref != "" || input.DedupeKey != "" {
		t.Fatalf("unexpected activity fields = %+v", input)
	}
	if input.Data["func"] != "timer" || input.Data["trigger"] != "timer" || input.Data["error"] != "Twitch rechazó ñ😀" {
		t.Fatalf("data = %+v", input.Data)
	}
	if _, exists := input.Data["key"]; exists {
		t.Fatalf("timer firing key must not leak into activity data: %+v", input.Data)
	}
	row := ast.BuildActivityRow(input, now)
	if row == nil {
		t.Fatal("BuildActivityRow returned nil")
	}
	if row["kind"] != "command" || row["name"] != "Hidratación😀" || row["outcome"] != "failed" || row["reason"] != "send_failed" {
		t.Fatalf("row = %+v", row)
	}
	data, ok := row["data"].(map[string]any)
	if !ok || data["func"] != "timer" || data["trigger"] != "timer" || data["error"] != "Twitch rechazó ñ😀" {
		t.Fatalf("row data = %+v", row["data"])
	}
	if row["actorID"] != "" || row["actorLogin"] != "" || row["actorName"] != "" || row["text"] != "" || row["ref"] != "" {
		t.Fatalf("timer row must have no actor/text/ref: %+v", row)
	}
}

func TestTimerCommandActivityOmitsEmptyErrorAndKeepsOKReasonEmpty(t *testing.T) {
	input := TimerCommandActivity(TimerActivity{
		ChannelID: "chan",
		Name:      "name",
		Trigger:   "timer",
		Func:      "timer",
		Outcome:   "ok",
	})
	if _, exists := input.Data["error"]; exists {
		t.Fatalf("empty error should be omitted: %+v", input.Data)
	}
	row := ast.BuildActivityRow(input, time.Unix(1700000000, 0).UTC())
	if row["outcome"] != "ok" || row["reason"] != "" {
		t.Fatalf("ok row = %+v", row)
	}
}

func TestRecordTimerCommandActivityNeverThrows(t *testing.T) {
	recorder := &capturingActivityRecorder{err: errors.New("mongo down")}
	RecordTimerCommandActivity(context.Background(), recorder, TimerActivity{ChannelID: "chan", Name: "name", Outcome: "ok"})
	if len(recorder.inputs) != 1 {
		t.Fatalf("recorded = %d", len(recorder.inputs))
	}
	RecordTimerCommandActivity(context.Background(), nil, TimerActivity{})
	panicking := &capturingActivityRecorder{panics: true}
	RecordTimerCommandActivity(context.Background(), panicking, TimerActivity{})
}
