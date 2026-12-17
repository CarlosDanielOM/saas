package clips

import (
	"math"
	"testing"

	"dimacron/internal/queue"
)

func policyTestJob(attempt float64) queue.Job {
	return queue.Job{
		ID:          "job-1",
		Job:         ClipRecommendationAnalysisJob,
		RequestedAt: "2026-09-02T00:00:00.000Z",
		Data:        map[string]any{"attempt": attempt},
	}
}

func TestClipFailureDispositions(t *testing.T) {
	job := policyTestJob(1)
	disposition := GetClipJobFailureDisposition(job, 2)
	if disposition.Action != "requeue" || disposition.Attempt != 2 {
		t.Fatalf("disposition = %#v", disposition)
	}
	if disposition.Job.Data["attempt"] != float64(2) {
		t.Fatalf("next job attempt = %#v", disposition.Job.Data["attempt"])
	}
	if job.Data["attempt"] != float64(1) {
		t.Fatal("original job data map mutated")
	}

	atCap := GetClipJobFailureDisposition(policyTestJob(2), 2)
	if atCap.Action != "dead-letter" || atCap.Attempt != 2 {
		t.Fatalf("cap disposition = %#v", atCap)
	}
	invalidCap := GetClipJobFailureDisposition(policyTestJob(1), math.NaN())
	if invalidCap.Action != "dead-letter" || invalidCap.Attempt != 1 {
		t.Fatalf("invalid cap disposition = %#v", invalidCap)
	}
	nonRetryable := GetClipWorkflowFailureDisposition(job, 3, boolPointer(false))
	if nonRetryable.Action != "dead-letter" || nonRetryable.Attempt != 1 {
		t.Fatalf("nonretryable = %#v", nonRetryable)
	}
	retryable := GetClipWorkflowFailureDisposition(job, 3, boolPointer(true))
	if retryable.Action != "requeue" || retryable.Attempt != 2 {
		t.Fatalf("retryable = %#v", retryable)
	}
	if !ShouldStopAfterHeartbeatFailure(3, 3) || ShouldStopAfterHeartbeatFailure(2, 3) {
		t.Fatal("heartbeat failure limit mismatch")
	}
	if !ShouldStopAfterHeartbeatFailure(2, math.NaN()) {
		t.Fatal("invalid heartbeat limit must fail closed to 2")
	}
}

func TestClipRecoveryDecisions(t *testing.T) {
	cases := []struct {
		state RecoveryState
		want  ClipRecommendationRecoveryAction
	}{
		{RecoveryState{Status: "processing", BillingStatus: "pending"}, RecoveryRerunAnalysis},
		{RecoveryState{Status: "completed", BillingStatus: "pending", AnalysisCompletedAt: true}, RecoveryRetryBilling},
		{RecoveryState{Status: "completed", BillingStatus: "failed", AnalysisCompletedAt: true}, RecoveryRetryBilling},
		{RecoveryState{Status: "completed", BillingStatus: "charged", AnalysisCompletedAt: true, NotificationStatus: "sent"}, RecoveryReturnCompleted},
		{RecoveryState{Status: "completed", BillingStatus: "pending"}, RecoveryReturnCompleted},
		{RecoveryState{Status: "completed", BillingStatus: "charged", AnalysisCompletedAt: true, NotificationStatus: "failed"}, RecoveryRetryNotification},
		{RecoveryState{Status: "completed", BillingStatus: "charged", AnalysisCompletedAt: true, NotificationStatus: "pending"}, RecoveryRetryNotification},
		{RecoveryState{Status: "processing", BillingStatus: "charged"}, RecoveryRefuseCharged},
	}
	for _, tc := range cases {
		if got := DecideClipRecommendationRecovery(tc.state); got != tc.want {
			t.Fatalf("state %#v = %q, want %q", tc.state, got, tc.want)
		}
	}
}
