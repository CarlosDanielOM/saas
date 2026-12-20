package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func baseResult(status string, now time.Time, duration any) bson.M {
	return bson.M{"status": status, "completedAt": now, "lockedUntil": nil, "leaseToken": nil, "nextAttemptAt": nil,
		"lastError": "", "lastErrorCode": "", "lastPrerequisiteKind": "", "lastAttemptDurationMs": duration, "skipReason": "",
		"deadLetteredAt": nil, "updatedAt": now}
}
func deadResult(code, reason string, now time.Time) bson.M {
	set := baseResult("dead", now, nil)
	set["deadLetteredAt"] = now
	set["lastErrorCode"] = code
	set["lastError"] = reason
	set["lastDeadLetterError"] = reason
	return set
}
func policyResult(status, reason string, now time.Time, duration any) bson.M {
	if status == "dead" {
		set := deadResult("policy_rejected", reason, now)
		set["lastAttemptDurationMs"] = duration
		return set
	}
	set := baseResult("skipped", now, duration)
	set["skipReason"] = reason
	return set
}

var retryDelays = []time.Duration{5 * time.Second, 30 * time.Second, 5 * time.Minute, 30 * time.Minute}
var metricSeconds = []int{30, 90, 210, 450, 750, 900}

func prerequisite(name string, e Event, now time.Time) (kind string, until, next time.Time) {
	kind = "other"
	until = e.JournaledAt.Add(24 * time.Hour)
	next = now.Add(30 * time.Second)
	switch {
	case strings.HasPrefix(name, "owner:"):
		kind = "owner"
	case strings.HasPrefix(name, "subject:"):
		kind = "subject"
	case strings.HasPrefix(name, "metric-session:"):
		kind = "metric"
		until = e.JournaledAt.Add(15 * time.Minute)
		for _, offset := range metricSeconds {
			next = e.JournaledAt.Add(time.Duration(offset) * time.Second)
			if next.After(now) {
				break
			}
		}
	}
	if e.ExpiresAt.Before(until) {
		until = e.ExpiresAt
	}
	if next.After(until) {
		next = until
	}
	return
}

func errorText(message string) string {
	message = strings.ToValidUTF8(message, "�")
	for i, n := 0, 0; i < len(message); n++ {
		if n == 8000 {
			return message[:i]
		}
		_, size := utf8.DecodeRuneInString(message[i:])
		i += size
	}
	return message
}

// Return the Mongo result and whether the claim's attempt must be refunded.
func outcome(e Event, err error, attempts, limit int, now time.Time, duration int64) (bson.M, bool) {
	if err == nil {
		set := baseResult("succeeded", now, duration)
		set["lastDeadLetterError"] = ""
		return set, false
	}
	var miss *missing
	var bad *contractError
	code, kind, message := "handler_failed", "", err.Error()
	exhausted := attempts >= limit
	refund := false
	next := now.Add(retryDelays[min(max(attempts-1, 0), len(retryDelays)-1)])
	switch {
	case errors.As(err, &miss):
		code, refund = "prerequisite_missing", true
		var until time.Time
		kind, until, next = prerequisite(miss.name, e, now)
		exhausted = !now.Before(until)
		if kind == "metric" && e.Type == "channel.follow.received" {
			// A follow needs no live stream. Allow a late stream start to
			// claim it on the usual schedule without recording a failure.
			if exhausted {
				return policyResult("skipped", "Offline follow: no stream session at follow time", now, duration), true
			}
			wait := baseResult("retry", now, duration)
			wait["completedAt"] = nil
			wait["nextAttemptAt"] = next
			wait["lastPrerequisiteKind"] = kind
			return wait, true
		}
		if exhausted {
			message = "Prerequisite horizon exceeded: " + miss.name
		}
	case errors.As(err, &bad):
		code, refund, exhausted = "contract_invalid", true, true
	}
	var set bson.M
	switch {
	case exhausted && kind == "metric":
		set = baseResult("skipped", now, duration)
		set["skipReason"] = errorText("Metric session recovery window exceeded: " + miss.name)
	case exhausted:
		set = deadResult(code, errorText(message), now)
		set["lastAttemptDurationMs"] = duration
	default:
		set = baseResult("retry", now, duration)
		set["completedAt"] = nil
		set["nextAttemptAt"] = next
		set["lastError"] = errorText(message)
	}
	set["lastErrorCode"] = code
	set["lastPrerequisiteKind"] = kind
	return set, refund
}
