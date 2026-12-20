package domain

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestBudgetAndRetention(t *testing.T) {
	e := followEvent()
	now := e.JournaledAt
	for i, delay := range []time.Duration{5 * time.Second, 30 * time.Second, 5 * time.Minute, 30 * time.Minute} {
		row, refund := outcome(e, errors.New("provider timeout"), i+1, 5, now, 1)
		if refund || row["status"] != "retry" || row["nextAttemptAt"] != now.Add(delay) || row["lastErrorCode"] != "handler_failed" {
			t.Fatal(row)
		}
	}
	message := strings.Repeat("猫", 7999) + "🌗🌏"
	row, refund := outcome(e, errors.New(message), 5, 5, now, 42)
	last := str(row["lastDeadLetterError"])
	if refund || row["status"] != "dead" || !utf8.ValidString(last) || utf8.RuneCountInString(last) != 8000 || !strings.HasSuffix(last, "🌗") {
		t.Fatal("lost UTF-8 error boundary")
	}
	row, refund = outcome(e, invalid("payload"), 1, 5, now, 1)
	if !refund || row["status"] != "dead" || row["lastErrorCode"] != "contract_invalid" {
		t.Fatal(row)
	}
	e.ExpiresAt = now.Add(2 * time.Second)
	err := fmt.Errorf("mapping: %w", Missing("owner:pinned"))
	row, refund = outcome(e, err, 5, 5, now, 1)
	if !refund || row["nextAttemptAt"] != e.ExpiresAt || row["lastPrerequisiteKind"] != "owner" {
		t.Fatal(row)
	}
	row, refund = outcome(e, err, 5, 5, e.ExpiresAt, 1)
	if !refund || row["status"] != "dead" || row["deadLetteredAt"] != e.ExpiresAt {
		t.Fatal(row)
	}
}

func TestMetricScheduleAndEphemeralBoundary(t *testing.T) {
	e := followEvent()
	e.Type = "channel.bits.received"
	age := time.Duration(0)
	for _, offset := range []int{30, 90, 210, 450, 750, 900} {
		row, refund := outcome(e, Missing("metric-session:42"), 5, 5, e.JournaledAt.Add(age), 0)
		age = time.Duration(offset) * time.Second
		if !refund || row["status"] != "retry" || row["nextAttemptAt"] != e.JournaledAt.Add(age) {
			t.Fatal(row)
		}
	}
	row, refund := outcome(e, Missing("metric-session:42"), 1, 5, e.JournaledAt.Add(age), 0)
	if !refund || row["status"] != "skipped" || row["deadLetteredAt"] != nil || row["lastError"] != "" || row["skipReason"] == "" {
		t.Fatal(row)
	}
	d := Definition{ID: "chat", MaxAge: 5 * time.Minute}
	e.OccurredAt = e.JournaledAt.Add(time.Hour)
	if status, _ := d.policy(e, e.JournaledAt.Add(5*time.Minute)); status != "skipped" {
		t.Fatal("future occurrence extended eligibility")
	}
	e.SchemaVersion = 2
	if status, _ := d.policy(e, e.JournaledAt); status != "dead" {
		t.Fatal("unsupported schema allowed")
	}
}

func TestFollowWithoutSession(t *testing.T) {
	e := followEvent()
	miss := Missing("metric-session:42")
	for _, step := range []struct{ age, next int }{{0, 30}, {30, 90}, {90, 210}, {210, 450}, {450, 750}, {750, 900}, {900, 0}} {
		row, refund := outcome(e, miss, 1, 5, e.JournaledAt.Add(time.Duration(step.age)*time.Second), 1)
		if !refund || row["lastErrorCode"] != "" || row["lastError"] != "" || row["deadLetteredAt"] != nil {
			t.Fatal(row)
		}
		if step.next == 0 {
			if row["status"] != "skipped" || !strings.HasPrefix(str(row["skipReason"]), "Offline follow") || row["nextAttemptAt"] != nil {
				t.Fatal(row)
			}
		} else if row["status"] != "retry" || row["lastPrerequisiteKind"] != "metric" || row["completedAt"] != nil || row["nextAttemptAt"] != e.JournaledAt.Add(time.Duration(step.next)*time.Second) {
			t.Fatal(row)
		}
	}
	e.ExpiresAt = e.JournaledAt.Add(10 * time.Second)
	if row, _ := outcome(e, miss, 1, 5, e.JournaledAt, 1); row["nextAttemptAt"] != e.ExpiresAt {
		t.Fatal(row)
	}
}
