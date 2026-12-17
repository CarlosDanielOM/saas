package commands

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/growth"
	"dimacron/internal/twitch"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type unavailableSettings struct{ err error }

func (s unavailableSettings) Database(context.Context, string) (*mongo.Database, error) {
	return nil, s.err
}

func TestFunctionsAndDeliveryShareRecorder(t *testing.T) {
	offline := errors.New("settings offline")
	client, err := New(&core.Env{Clock: pausedClock{}, Vars: core.MapVars{}, Mongo: unavailableSettings{offline}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	defer client.Close(ctx)
	if client.log == nil || client.Activity != client.log || client.Delivery.Activity != client.log ||
		client.Delivery.Send != client || client.Delivery.Execute != client {
		t.Fatal("command delivery lost its shared dependencies")
	}
	if client.log.idle != nil || client.triggers.producer != nil {
		t.Fatal("registration started a producer")
	}

	var rows []bson.M
	client.log.sink = func(_ context.Context, _ *core.Env, batch []bson.M) error {
		rows = append(rows, batch...)
		return nil
	}
	var sent []string
	client.send = func(_ context.Context, channel, text, reply string) twitch.ChatResult {
		if channel != "42" || reply != "" {
			t.Fatalf("unexpected destination %q reply %q", channel, reply)
		}
		sent = append(sent, text)
		return twitch.ChatResult{Outcome: twitch.ChatSent, Text: text, Status: 200}
	}

	client.Activity.RecordActivity(ast.ActivityInput{Kind: "system", Name: "action", ChannelID: "42"})
	ec := ast.NewExecutionContext()
	ec.BroadcasterID = "42"
	// A refused voice request records directly through Deps.Activity.
	if _, err := client.Engine.Render(ctx, "$(tts 🎤)", ec); !errors.Is(err, offline) {
		t.Fatal(err)
	}
	out, err := client.Engine.Render(ctx, "$(chat.send 🌙)星", ec)
	if err != nil || out.Text != "星" {
		t.Fatal(out, err)
	}
	msg := &ast.DeliveryMessage{ParsedText: out.Text, Origin: "timer"}
	result, err := client.Delivery.Deliver(ctx, "42", msg, true)
	if err != nil || result.Error || result.Sent != 1 || !slices.Equal(sent, []string{"🌙", "星"}) {
		t.Fatal(result, sent, err)
	}
	if err := client.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 || rows[0]["name"] != "action" ||
		rows[1]["kind"] != "voice" || rows[1]["outcome"] != "failed" || rows[1]["text"] != "🎤" ||
		rows[2]["name"] != "bot" || rows[2]["text"] != "🌙" ||
		rows[3]["name"] != "timer" || rows[3]["text"] != "星" {
		t.Fatal(rows)
	}
}

func TestDryRunDoesNotStartRecorders(t *testing.T) {
	client, err := New(&core.Env{Args: []string{"--dry-run"}, Clock: pausedClock{}, Vars: core.MapVars{}})
	if err != nil {
		t.Fatal(err)
	}
	client.Activity.RecordActivity(ast.ActivityInput{Kind: "system", Name: "action"})
	client.triggers.RecordTriggerSent("42", "chat:message")
	client.triggers.RecordAIRequested("42", "request")
	client.triggers.RecordAIAnswered("42", "request", 123, 7)
	client.send = func(context.Context, string, string, string) twitch.ChatResult {
		t.Error("dry run reached the chat transport")
		return twitch.ChatResult{}
	}
	if _, err := client.Send(t.Context(), "42", "hello", ast.ChatDelivery{}); !errors.Is(err, core.ErrDryRun) {
		t.Error(err)
	}
	if client.log.idle != nil || client.triggers.producer != nil {
		t.Error("dry run activated background work")
	}
	if err := client.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestTriggerProducerSharedAndDrained(t *testing.T) {
	env := &core.Env{Clock: pausedClock{}, Vars: core.MapVars{}}
	client, err := New(env)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close(t.Context())
	client.triggers.RecordAIRequested("", "request")
	client.triggers.RecordAIAnswered("", "request", 123, 7)
	client.triggers.RecordAIRequested("42", "")
	client.triggers.RecordAIAnswered("42", "", 123, 7)
	if client.triggers.producer != nil {
		t.Fatal("incomplete AI event acquired a producer")
	}
	worker := growth.New(env)
	defer worker.Close(t.Context())
	client.triggers.RecordAIRequested("42", "request")
	if client.triggers.producer != worker {
		t.Fatal("AI did not reuse the worker producer")
	}
	client.triggers.RecordAIAnswered("42", "request", 123, 7)
	for range 2 {
		client.triggers.RecordTriggerSent("42", "chat:message")
		if client.triggers.producer != worker {
			t.Fatal("trigger did not reuse the worker producer")
		}
	}
	if err := client.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A drained producer is removed from the process cache. A new worker
	// can reuse this Env without a late submission joining its producer.
	next := growth.New(env)
	defer next.Close(t.Context())
	if next == worker {
		t.Fatal("command shutdown left the shared producer open")
	}
	client.triggers.RecordTriggerSent("42", "chat:late")
	if client.triggers.producer != worker {
		t.Fatal("late submission acquired a new producer")
	}
}
