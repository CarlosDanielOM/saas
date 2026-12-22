// Package lab runs the independent, disposable cron behavior checks.
package lab

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// Independent oracle from dimabot/src/workers/cron.index.ts at bb6f4075.
var workers = [...]string{
	"dashboard-activity", "raid-analytics", "stream-activity", "goals",
	"duel", "widgets", "credit-gifts", "semantic-moderation",
	"roulette-actions", "roulette-completion", "follow-defense-baseline",
	"raid-sessions", "follow-defense-actions", "follow-defense", "follow-ledger",
	"stream-analytics", "domain-events", "eventsub-reconciliation",
	"free-credit-reset", "ai-usage-receipts", "ai-usage-backfill", "tts-usage",
	"stream-memory", "temporary-roles", "timer", "activation-reminder",
	"vod-clip-recommender", "chat-log-retention", "media-optimize",
	"growth-commercial", "growth-delivery", "billing-emails",
}

type check = func(context.Context, *Suite) error
type registrations map[string][]check

var cases = make(registrations)

// Register is for case package init functions only. Keep duplicates so the
// runner can diagnose every missing or duplicate case before opening stores.
func Register(name string, run func(context.Context, *Suite) error) {
	cases[name] = append(cases[name], run)
}

func (r registrations) validate() error {
	var problems []error
	for name := range r {
		if !slices.Contains(workers[:], name) {
			problems = append(problems, fmt.Errorf("unknown worker %q", name))
		}
	}
	for _, name := range workers {
		if list := r[name]; len(list) != 1 || list[0] == nil {
			problems = append(problems, fmt.Errorf("%s requires exactly one non-nil check, got %d registrations", name, len(list)))
		}
	}
	return errors.Join(problems...)
}
