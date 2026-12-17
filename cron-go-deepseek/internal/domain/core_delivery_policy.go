package domain

import (
	"strconv"
	"time"
)

// DeliveryPolicy is the schema/age/replay policy a consumer applies to an
// event. MaxEventAgeMs is nil when the consumer has no age cutoff.
type DeliveryPolicy struct {
	Consumer       string
	SchemaVersions []int
	AdminReplay    bool
	MaxEventAgeMs  *int64
}

// MaxAge returns a pointer for a millisecond age limit; it is a small helper
// for registry and test literals.
func MaxAge(ms int64) *int64 {
	return &ms
}

// PolicyDecision is the result of evaluating a delivery policy.
type PolicyDecision struct {
	Status string // "eligible", "dead" or "skipped"
	Reason string
}

// SchemaCompatible reports whether the event schema version is accepted by
// the policy. An empty schema version list accepts every version.
func SchemaCompatible(policy DeliveryPolicy, schemaVersion int) bool {
	if len(policy.SchemaVersions) == 0 {
		return true
	}
	for _, version := range policy.SchemaVersions {
		if version == schemaVersion {
			return true
		}
	}
	return false
}

// EvaluateDeliveryPolicy mirrors evaluateDomainEventDeliveryPolicy. Age uses
// the earlier of occurrence and journal time so future provider clocks cannot
// extend an ephemeral delivery, and the boundary is inclusive.
func EvaluateDeliveryPolicy(policy DeliveryPolicy, event Envelope, now time.Time) PolicyDecision {
	if !SchemaCompatible(policy, event.SchemaVersion) {
		return PolicyDecision{
			Status: "dead",
			Reason: formatUnsupportedSchema(policy.Consumer, event.SchemaVersion),
		}
	}
	if policy.MaxEventAgeMs != nil {
		if event.OccurredAt.IsZero() {
			return PolicyDecision{
				Status: "dead",
				Reason: "Invalid occurrence or journal time for age-limited consumer " + policy.Consumer,
			}
		}
		ageOrigin := event.OccurredAt
		if !event.JournaledAt.IsZero() && event.JournaledAt.Before(ageOrigin) {
			ageOrigin = event.JournaledAt
		}
		age := now.Sub(ageOrigin)
		if age >= time.Duration(*policy.MaxEventAgeMs)*time.Millisecond {
			return PolicyDecision{
				Status: "skipped",
				Reason: formatMaxAge(policy.Consumer, *policy.MaxEventAgeMs),
			}
		}
	}
	return PolicyDecision{Status: "eligible"}
}

// CanAdminReplay reports whether a retained event may be replayed for the
// consumer. It fails closed for missing policy, disabled replay, expired
// journal rows, incompatible schemas and age-limited stale events.
func CanAdminReplay(policy *DeliveryPolicy, event *Envelope, now time.Time) bool {
	if policy == nil || !policy.AdminReplay || event == nil {
		return false
	}
	if event.ExpiresAt.IsZero() || !event.ExpiresAt.After(now) {
		return false
	}
	return EvaluateDeliveryPolicy(*policy, *event, now).Status == "eligible"
}

func formatUnsupportedSchema(consumer string, version int) string {
	return "Unsupported schema version " + strconv.Itoa(version) + " for " + consumer
}

func formatMaxAge(consumer string, ms int64) string {
	return "Event exceeds maxEventAgeMs " + strconv.FormatInt(ms, 10) + " for " + consumer
}
