package ast

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"dimacron/internal/core"
)

// Message is rendered text plus its deferred references.
type Message struct {
	ParsedText string
	References []CommandReferenceRequest
}

// DeliveryMessage is a message plus activity facts. ReferencePath names it
// among other deliveries for the same chat message ("chat", "keyword:<id>");
// its references get "<path>/<index>".
type DeliveryMessage struct {
	ParsedText    string
	References    []CommandReferenceRequest
	Origin        string
	Actor         *ActivityActor
	ReferencePath string
}

// SendResult is a chat send outcome. Sent counts messages really sent by
// this delivery and its references.
type SendResult struct {
	Error   bool
	Message string
	Status  int
	Sent    int
}

// ChatSender sends one chat message. An error is a transport failure (TS
// throw); a refused send is SendResult.Error.
type ChatSender interface {
	Send(ctx context.Context, channelID, text string, delivery ChatDelivery) (SendResult, error)
}

// ReferenceResult is what the command handler returns for a reference.
type ReferenceResult struct {
	Error      bool
	Message    string
	Type       string
	References []CommandReferenceRequest
}

// ReferenceExecutor runs a referenced command (internal/commands).
type ReferenceExecutor interface {
	ExecuteReference(ctx context.Context, req CommandReferenceRequest) (ReferenceResult, error)
}

// Delivery sends rendered messages and executes their references.
type Delivery struct {
	Send     ChatSender
	Execute  ReferenceExecutor
	Activity ActivityRecorder
	Log      core.Logger
	Clock    core.Clock
}

func (d *Delivery) elapsedMs(start int64) *int64 {
	ms := d.nowMs() - start
	return &ms
}

func (d *Delivery) nowMs() int64 {
	if d.Clock != nil {
		return d.Clock.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

// Deliver sends the outer text first, then runs references in authored
// order. Rendered text is never parsed again. An empty outer message still
// dispatches references. A failed send stops the chain and is returned; a
// failing reference is recorded and logged, never returned.
func (d *Delivery) Deliver(ctx context.Context, channelID string, msg *DeliveryMessage, chatEnabled bool) (SendResult, error) {
	references := msg.References
	msg.References = nil
	text := Trim(msg.ParsedText)
	sent := 0
	if chatEnabled && text != "" {
		res, err := d.Send.Send(ctx, channelID, text, ChatDelivery{Origin: msg.Origin, Actor: msg.Actor})
		if err != nil {
			return SendResult{}, err
		}
		if res.Error {
			return res, nil
		}
		sent++
	}
	for index, req := range references {
		if err := ctx.Err(); err != nil {
			return SendResult{}, err
		}
		path := msg.ReferencePath + "/" + strconv.Itoa(index)
		n, stop, err := d.runReference(ctx, channelID, req, path, chatEnabled)
		if err != nil {
			return SendResult{}, err
		}
		if stop != nil {
			return *stop, nil
		}
		sent += n
	}
	return SendResult{Error: false, Message: "AST message delivered", Status: 200, Sent: sent}, nil
}

// runReference executes one reference. stop is a failed nested send.
func (d *Delivery) runReference(ctx context.Context, channelID string, req CommandReferenceRequest, path string, chatEnabled bool) (sent int, stop *SendResult, abort error) {
	start := d.nowMs()
	recorded := false
	record := func(outcome CommandResult, failure any) {
		recorded = true
		attempt := CommandAttempt{
			CommandResult: outcome, ChannelID: req.ChannelID, Name: "!" + req.CommandName,
			Trigger: TriggerReference, Event: req.EventData,
			Key: path + ":" + Lower(req.CommandName), DurationMs: d.elapsedMs(start),
		}
		if outcome.Outcome == "failed" {
			attempt.Error = ErrorText(failure)
		}
		RecordCommandActivity(d.Activity, attempt)
	}
	fail := func(err error) {
		if !recorded {
			record(CommandResult{Outcome: "failed", Reason: "error"}, err)
		}
		if d.Log != nil {
			d.Log.Error("AST command reference failed", core.Fields{
				"channelID": channelID, "command": req.CommandName, "error": err.Error()})
		}
	}
	defer func() {
		if p := recover(); p != nil {
			fail(panicError(p))
			sent, stop, abort = 0, nil, nil
		}
	}()

	result, err := d.Execute.ExecuteReference(ctx, req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		fail(err)
		return 0, nil, nil
	}
	if outcome, ok := CommandResultOutcome(result.Type, result.Error); ok {
		record(outcome, result.Message)
	}
	if result.Error {
		return 0, nil, nil
	}
	nested, err := d.Deliver(ctx, req.ChannelID, &DeliveryMessage{
		ParsedText: result.Message, References: result.References,
		Origin: "command", Actor: ChatActor(req.EventData), ReferencePath: path,
	}, chatEnabled)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		fail(fmt.Errorf("deliver reference: %w", err))
		return 0, nil, nil
	}
	if nested.Error {
		return 0, &nested, nil
	}
	return nested.Sent, nil, nil
}

// MessageFromRun collects a rendered text and the run's queued references.
func MessageFromRun(text string, ec *ExecutionContext) Message {
	return Message{ParsedText: text, References: ec.Run.TakeReferences()}
}
