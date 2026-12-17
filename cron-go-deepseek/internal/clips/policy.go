package clips

import (
	"math"

	"dimacron/internal/queue"
)

// ClipJobFailureDisposition describes whether a failed job retries or dies.
type ClipJobFailureDisposition struct {
	Action  string
	Attempt float64
	Job     queue.Job
}

// GetClipJobAttempt mirrors getClipJobAttempt.
func GetClipJobAttempt(job queue.Job) float64 {
	raw := DataValue(job.Data, "attempt")
	attempt := JSOrNumber(raw, 1)
	if !finite(attempt) || attempt <= 0 {
		return 1
	}
	return math.Floor(attempt)
}

// GetClipJobFailureDisposition mirrors getClipJobFailureDisposition.
func GetClipJobFailureDisposition(job queue.Job, maxAttempts float64) ClipJobFailureDisposition {
	attempt := GetClipJobAttempt(job)
	attemptLimit := float64(1)
	if finite(maxAttempts) {
		attemptLimit = math.Max(1, math.Floor(maxAttempts))
	}
	if attempt >= attemptLimit {
		return ClipJobFailureDisposition{Action: "dead-letter", Attempt: attempt, Job: job}
	}
	nextAttempt := attempt + 1
	nextData := CloneJobData(job.Data)
	if nextData == nil {
		nextData = map[string]any{}
	}
	nextData["attempt"] = nextAttempt
	nextJob := job
	nextJob.Data = nextData
	return ClipJobFailureDisposition{Action: "requeue", Attempt: nextAttempt, Job: nextJob}
}

// GetClipWorkflowFailureDisposition mirrors getClipWorkflowFailureDisposition.
func GetClipWorkflowFailureDisposition(job queue.Job, maxAttempts float64, retryable *bool) ClipJobFailureDisposition {
	if retryable != nil && !*retryable {
		return ClipJobFailureDisposition{
			Action:  "dead-letter",
			Attempt: GetClipJobAttempt(job),
			Job:     job,
		}
	}
	return GetClipJobFailureDisposition(job, maxAttempts)
}

// ShouldStopAfterHeartbeatFailure mirrors shouldStopAfterHeartbeatFailure.
func ShouldStopAfterHeartbeatFailure(consecutiveFailures float64, failureLimit float64) bool {
	limit := float64(2)
	if finite(failureLimit) {
		limit = math.Max(2, math.Floor(failureLimit))
	}
	return math.Max(0, math.Floor(consecutiveFailures)) >= limit
}
