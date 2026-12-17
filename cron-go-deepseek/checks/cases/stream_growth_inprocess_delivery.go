package main

// Complementary IN-PROCESS checks for the growth-delivery worker. They run the
// actual growthdelivery.Run with the real growth.New(env) integration client
// against the shared disposable Suite Mongo/Redis; the network boundary is a
// strictly fake HTTP Doer and no live engine is contacted. These checks are
// distinct from the CLI child-process dry-run/inert/credential cases in
// stream_growth_cases.go and do not register another lab worker.

import (
	"context"
	"fmt"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/integrations/growth"
	"dimacron/internal/jobs/growthdelivery"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	streamGrowthInProcessDeliverySuccessID = "11111111111111111111111111111111"
	streamGrowthInProcessDeliveryRetryID   = "22222222222222222222222222222222"
	streamGrowthInProcessDeliveryRejectID  = "33333333333333333333333333333333"
	streamGrowthInProcessDeliveryAnonRef   = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
)

var streamGrowthInProcessDeliveryOutboxIDs = []string{
	streamGrowthInProcessDeliverySuccessID,
	streamGrowthInProcessDeliveryRetryID,
	streamGrowthInProcessDeliveryRejectID,
}

func streamGrowthInProcessDelivery(ctx context.Context, s *lab.Suite) error {
	streamGrowthRememberInProcessSecrets(s)
	if err := streamGrowthInProcessDeliveryStrictURL(ctx, s); err != nil {
		return err
	}
	if err := streamGrowthInProcessDeliverySuccess(ctx, s); err != nil {
		return err
	}
	if err := streamGrowthInProcessDeliveryRetry503(ctx, s); err != nil {
		return err
	}
	if err := streamGrowthInProcessDeliveryReject409(ctx, s); err != nil {
		return err
	}
	return streamRequireGrowthSentinels(ctx, s, "in-process growth-delivery")
}

func streamGrowthInProcessDeliveryVars() map[string]string {
	return map[string]string{
		"GROWTH_URL":        streamGrowthInProcessURL,
		"GROWTH_INGEST_KEY": streamGrowthInProcessIngestKey,
	}
}

func streamGrowthInProcessDeliveryBody(eventID string, occurredAt time.Time) (string, error) {
	serialized, err := growth.SerializeEvent(growth.Event{
		"event_id":    eventID,
		"occurred_at": occurredAt,
		"type":        "visit",
		"anon_ref":    streamGrowthInProcessDeliveryAnonRef,
		"source":      "direct",
	})
	if err != nil {
		return "", fmt.Errorf("serialize in-process delivery event %s: %w", eventID, err)
	}
	body, err := serialized.Body()
	if err != nil {
		return "", fmt.Errorf("body in-process delivery event %s: %w", eventID, err)
	}
	return body, nil
}

func streamGrowthInsertDeliveryRow(
	ctx context.Context,
	s *lab.Suite,
	eventID, body string,
	nextAt, expiresAt time.Time,
	label string,
) error {
	return streamInsert(ctx, s, streamGrowthOutboxCollection, bson.M{
		"_id":        eventID,
		"body":       body,
		"anon_ref":   streamGrowthInProcessDeliveryAnonRef,
		"attempts":   int64(0),
		"next_at":    nextAt,
		"expires_at": expiresAt,
		"lease":      nil,
	}, label+" outbox row")
}

func streamGrowthInProcessDeliveryStrictURL(ctx context.Context, s *lab.Suite) error {
	const label = "in-process growth-delivery strict URL"
	if err := streamGrowthResetDeliveryStorage(ctx, s, streamGrowthInProcessDeliveryOutboxIDs); err != nil {
		return err
	}
	clock := newStreamGrowthFakeClock(streamGrowthInProcessBaseTime)
	doer := newStreamGrowthFakeDoer()
	env, _, _ := streamGrowthInProcessSuiteEnv(s, "growth-delivery", "growth_delivery", map[string]string{
		"GROWTH_URL":        "http://127.0.0.1:3212",
		"GROWTH_INGEST_KEY": streamGrowthInProcessIngestKey,
	}, clock, doer)
	err := growthdelivery.Run(ctx, env)
	if err := streamGrowthRequireStartupRejected(err, "invalid growth delivery credentials", label); err != nil {
		return err
	}
	if _, err := streamGrowthRequireHTTPCalls(doer, 0, label); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthHealthCollection, bson.M{}, 0, label+" health"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthOutboxCollection, bson.M{}, 1, label+" outbox"); err != nil {
		return err
	}
	return streamRequireGrowthSentinels(ctx, s, label)
}

func streamGrowthInProcessDeliverySuccess(ctx context.Context, s *lab.Suite) error {
	const label = "in-process growth-delivery success"
	if err := streamGrowthResetDeliveryStorage(ctx, s, streamGrowthInProcessDeliveryOutboxIDs); err != nil {
		return err
	}
	base := streamGrowthInProcessBaseTime
	passNow := base.Add(streamGrowthInProcessClockJump)
	expiresAt := passNow.Add(48 * time.Hour)
	body, err := streamGrowthInProcessDeliveryBody(streamGrowthInProcessDeliverySuccessID, base.Add(time.Minute))
	if err != nil {
		return err
	}
	if err := streamGrowthInsertDeliveryRow(ctx, s, streamGrowthInProcessDeliverySuccessID, body,
		passNow.Add(-5*time.Second), expiresAt, label); err != nil {
		return err
	}

	doer := newStreamGrowthFakeDoer().Push(200, `{"accepted":1,"deduplicated":0}`)
	clock := newStreamGrowthFakeClock(base)
	env, mongoAdapter, _ := streamGrowthInProcessSuiteEnv(s, "growth-delivery", "growth_delivery", streamGrowthInProcessDeliveryVars(), clock, doer)
	if err := growthdelivery.Run(ctx, env); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if !mongoAdapter.HasCaller("growth-delivery") {
		return fmt.Errorf("%s: worker did not use shared lab Mongo through growth-delivery caller", label)
	}
	calls, err := streamGrowthRequireHTTPCalls(doer, 1, label)
	if err != nil {
		return err
	}
	if err := streamGrowthRequireHTTPCall(calls[0], "POST", streamGrowthInProcessURL+streamGrowthInProcessEventsPath, streamGrowthInProcessIngestKey, label+" request"); err != nil {
		return err
	}
	if want := `{"events":[` + body + `]}`; calls[0].Body != want {
		return fmt.Errorf("%s: request body = %q, want %q", label, calls[0].Body, want)
	}

	if err := streamRequireCount(ctx, s, streamGrowthOutboxCollection, bson.M{"_id": streamGrowthInProcessDeliverySuccessID}, 0, label+" acked row"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthOutboxCollection, bson.M{}, 1, label+" remaining outbox"); err != nil {
		return err
	}
	queueHealth, err := streamRequireFound(ctx, s, streamGrowthHealthCollection, bson.M{"_id": "queue:runtime"}, label+" queue ack")
	if err != nil {
		return err
	}
	if err := streamRequireIntField(queueHealth, "accepted", 1, label+" accepted"); err != nil {
		return err
	}
	if err := streamGrowthRequireCounter(queueHealth, 0, label+" deduplicated", "deduplicated"); err != nil {
		return err
	}
	if err := streamGrowthRequireCounter(queueHealth, 0, label+" rejected", "rejected"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(queueHealth["updated_at"], passNow, label+" queue ack updated_at"); err != nil {
		return err
	}
	return streamRequireGrowthSentinels(ctx, s, label)
}

func streamGrowthInProcessDeliveryRetry503(ctx context.Context, s *lab.Suite) error {
	const label = "in-process growth-delivery 503"
	if err := streamGrowthResetDeliveryStorage(ctx, s, streamGrowthInProcessDeliveryOutboxIDs); err != nil {
		return err
	}
	base := streamGrowthInProcessBaseTime
	passNow := base.Add(streamGrowthInProcessClockJump)
	expiresAt := passNow.Add(48 * time.Hour)
	body, err := streamGrowthInProcessDeliveryBody(streamGrowthInProcessDeliveryRetryID, base.Add(time.Minute))
	if err != nil {
		return err
	}
	if err := streamGrowthInsertDeliveryRow(ctx, s, streamGrowthInProcessDeliveryRetryID, body,
		passNow.Add(-5*time.Second), expiresAt, label); err != nil {
		return err
	}

	doer := newStreamGrowthFakeDoer().Push(503, "unavailable")
	clock := newStreamGrowthFakeClock(base)
	env, _, _ := streamGrowthInProcessSuiteEnv(s, "growth-delivery", "growth_delivery", streamGrowthInProcessDeliveryVars(), clock, doer)
	err = growthdelivery.Run(ctx, env)
	if err := streamGrowthRequirePassFailed(err, label); err != nil {
		return err
	}
	calls, err := streamGrowthRequireHTTPCalls(doer, 1, label)
	if err != nil {
		return err
	}
	if err := streamGrowthRequireHTTPCall(calls[0], "POST", streamGrowthInProcessURL+streamGrowthInProcessEventsPath, streamGrowthInProcessIngestKey, label+" request"); err != nil {
		return err
	}
	if want := `{"events":[` + body + `]}`; calls[0].Body != want {
		return fmt.Errorf("%s: request body = %q, want %q", label, calls[0].Body, want)
	}
	failedBody := calls[0].Body

	row, err := streamRequireFound(ctx, s, streamGrowthOutboxCollection, bson.M{"_id": streamGrowthInProcessDeliveryRetryID}, label+" retained row")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(row, "body", body, label+" retained body"); err != nil {
		return err
	}
	if err := streamRequireIntField(row, "attempts", 1, label+" retained attempts"); err != nil {
		return err
	}
	if err := streamRequireNilField(row, "lease", label+" retained lease"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(row["next_at"], passNow.Add(5*time.Second), label+" retained next_at"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(row["expires_at"], expiresAt, label+" retained expires_at"); err != nil {
		return err
	}
	if err := streamRequireNilField(row, "dead", label+" retained dead"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthHealthCollection, bson.M{"_id": "queue:runtime"}, 0, label+" failed queue health"); err != nil {
		return err
	}

	// A later pass after the backoff window retries the same row and sends the
	// byte-identical payload before removing it and persisting the ACK.
	base2 := base.Add(10 * time.Minute)
	passNow2 := base2.Add(streamGrowthInProcessClockJump)
	doer2 := newStreamGrowthFakeDoer().Push(200, `{"accepted":1,"deduplicated":0}`)
	clock2 := newStreamGrowthFakeClock(base2)
	env2, _, _ := streamGrowthInProcessSuiteEnv(s, "growth-delivery", "growth_delivery", streamGrowthInProcessDeliveryVars(), clock2, doer2)
	if err := growthdelivery.Run(ctx, env2); err != nil {
		return fmt.Errorf("%s retry run: %w", label, err)
	}
	calls2, err := streamGrowthRequireHTTPCalls(doer2, 1, label+" retry")
	if err != nil {
		return err
	}
	if err := streamGrowthRequireHTTPCall(calls2[0], "POST", streamGrowthInProcessURL+streamGrowthInProcessEventsPath, streamGrowthInProcessIngestKey, label+" retry request"); err != nil {
		return err
	}
	if calls2[0].Body != failedBody {
		return fmt.Errorf("%s retry body differs from failed attempt: got %q, want %q", label, calls2[0].Body, failedBody)
	}
	if err := streamRequireCount(ctx, s, streamGrowthOutboxCollection, bson.M{"_id": streamGrowthInProcessDeliveryRetryID}, 0, label+" retried row"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthOutboxCollection, bson.M{}, 1, label+" remaining outbox"); err != nil {
		return err
	}
	queueHealth, err := streamRequireFound(ctx, s, streamGrowthHealthCollection, bson.M{"_id": "queue:runtime"}, label+" retry queue ack")
	if err != nil {
		return err
	}
	if err := streamRequireIntField(queueHealth, "accepted", 1, label+" retry accepted"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(queueHealth["updated_at"], passNow2, label+" retry updated_at"); err != nil {
		return err
	}
	return streamRequireGrowthSentinels(ctx, s, label+" retry")
}

func streamGrowthInProcessDeliveryReject409(ctx context.Context, s *lab.Suite) error {
	const label = "in-process growth-delivery 409"
	if err := streamGrowthResetDeliveryStorage(ctx, s, streamGrowthInProcessDeliveryOutboxIDs); err != nil {
		return err
	}
	base := streamGrowthInProcessBaseTime
	passNow := base.Add(streamGrowthInProcessClockJump)
	expiresAt := passNow.Add(48 * time.Hour)
	body, err := streamGrowthInProcessDeliveryBody(streamGrowthInProcessDeliveryRejectID, base.Add(time.Minute))
	if err != nil {
		return err
	}
	if err := streamGrowthInsertDeliveryRow(ctx, s, streamGrowthInProcessDeliveryRejectID, body,
		passNow.Add(-5*time.Second), expiresAt, label); err != nil {
		return err
	}

	doer := newStreamGrowthFakeDoer().Push(409, `{"error":"conflict"}`)
	clock := newStreamGrowthFakeClock(base)
	env, _, _ := streamGrowthInProcessSuiteEnv(s, "growth-delivery", "growth_delivery", streamGrowthInProcessDeliveryVars(), clock, doer)
	err = growthdelivery.Run(ctx, env)
	if err := streamGrowthRequirePassFailed(err, label); err != nil {
		return err
	}
	calls, err := streamGrowthRequireHTTPCalls(doer, 1, label)
	if err != nil {
		return err
	}
	if err := streamGrowthRequireHTTPCall(calls[0], "POST", streamGrowthInProcessURL+streamGrowthInProcessEventsPath, streamGrowthInProcessIngestKey, label+" request"); err != nil {
		return err
	}
	if want := `{"events":[` + body + `]}`; calls[0].Body != want {
		return fmt.Errorf("%s: request body = %q, want %q", label, calls[0].Body, want)
	}

	row, err := streamRequireFound(ctx, s, streamGrowthOutboxCollection, bson.M{"_id": streamGrowthInProcessDeliveryRejectID}, label+" rejected row")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(row, "body", body, label+" rejected body"); err != nil {
		return err
	}
	if err := streamRequireIntField(row, "attempts", 1, label+" rejected attempts"); err != nil {
		return err
	}
	if err := streamRequireNilField(row, "lease", label+" rejected lease"); err != nil {
		return err
	}
	if err := streamRequireStringField(row, "dead", "rejected", label+" dead marker"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(row["next_at"], growth.DeadAt(), label+" rejected next_at"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(row["expires_at"], expiresAt, label+" rejected expires_at"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthOutboxCollection, bson.M{}, 2, label+" remaining outbox"); err != nil {
		return err
	}
	queueHealth, err := streamRequireFound(ctx, s, streamGrowthHealthCollection, bson.M{"_id": "queue:runtime"}, label+" rejected queue health")
	if err != nil {
		return err
	}
	if err := streamGrowthRequireCounter(queueHealth, 0, label+" accepted", "accepted"); err != nil {
		return err
	}
	if err := streamRequireIntField(queueHealth, "rejected", 1, label+" rejected counter"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(queueHealth["updated_at"], passNow, label+" rejected updated_at"); err != nil {
		return err
	}
	return streamRequireGrowthSentinels(ctx, s, label)
}
