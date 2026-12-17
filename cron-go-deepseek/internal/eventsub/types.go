// Package eventsub ports the Twitch EventSub condition, policy, subscription
// catalog, Twitch subscription client and reconciliation engine shared by the
// eventsub-reconciliation cron worker. It contains no worker loop, Redis lock
// or MongoDB adapter; those stay with the job package.
package eventsub

import (
	"context"
	"time"

	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

// Channel is one active broadcaster account (map insertion order matters for
// the reconciliation loop, matching the TypeScript Map iteration order).
type Channel struct {
	ID   string
	Name string
}

// RemoteSubscription is one subscription returned by the Twitch Helix
// EventSub subscriptions endpoint. Raw keeps the complete provider document
// for the legacy bits sync spread.
type RemoteSubscription struct {
	ID        string
	Status    string
	Type      string
	Version   string
	Condition map[string]any
	CreatedAt string
	Transport map[string]any
	Cost      float64
	Raw       map[string]any
}

// ListResult is the result of getEventsubs. Provider HTTP errors are returned
// in Error/Message with a nil Go error, matching the baseline response object;
// transport and JSON decode failures return a Go error.
type ListResult struct {
	Subscriptions []RemoteSubscription
	Complete      bool
	DataValid     bool
	Total         int
	Error         string
	Message       string
	Status        int
}

// OperationError is the error object returned by subscribeTwitchEvent and
// unsubscribeTwitchEvent without throwing.
type OperationError struct {
	Error   string
	Message string
	Status  int
}

// SubscribeOptions mirrors the baseline options object.
type SubscribeOptions struct {
	IgnoreExisting bool
	AppAuthOnly    bool
}

// SubscribeResult is either a subscription response or a handled provider
// error.
type SubscribeResult struct {
	Response map[string]any
	Error    *OperationError
}

// UnsubscribeResult reports either success or a handled provider error.
type UnsubscribeResult struct {
	OK      bool
	Status  int
	Error   string
	Message string
}

// BitsMigrationResult mirrors BitsEventsubMigrationResult.
type BitsMigrationResult struct {
	CanonicalEventsub  map[string]any
	HadCanonicalBefore bool
	HadLegacyBefore    bool
	CreatedCanonical   bool
	RemovedLegacyCount int
	Errors             []string
}

// ReconciliationResult is the exact result object logged by the worker.
type ReconciliationResult struct {
	ActiveChannels             int
	RemoteSubscriptions        int
	StaleLocalRemoved          int
	RemoteSubscriptionsRemoved int
	LocalSubscriptionsSynced   int
	SubscriptionsCreated       int
	Errors                     []string
}

// Fields returns the exact camelCase log/metric field names.
func (r ReconciliationResult) Fields() map[string]any {
	errs := r.Errors
	if errs == nil {
		errs = []string{}
	}
	return map[string]any{
		"activeChannels":             r.ActiveChannels,
		"remoteSubscriptions":        r.RemoteSubscriptions,
		"staleLocalRemoved":          r.StaleLocalRemoved,
		"remoteSubscriptionsRemoved": r.RemoteSubscriptionsRemoved,
		"localSubscriptionsSynced":   r.LocalSubscriptionsSynced,
		"subscriptionsCreated":       r.SubscriptionsCreated,
		"errors":                     errs,
	}
}

// ReconcileOptions are the bounded settings passed by the worker.
type ReconcileOptions struct {
	RequestDelay           time.Duration
	MissingGrace           time.Duration
	CircuitBreakerRatio    *float64
	CircuitBreakerMinCount *int
	ShouldContinue         func(context.Context) (bool, error)
}

// AccountDirectory is the shared Twitch account cache/token surface owned by
// the Twitch integration. The worker Setup syncs accounts through it and
// subscribe validates the streamer and its cached token through it.
type AccountDirectory interface {
	GetTwitchAccountsFromDB(ctx context.Context) ([]twitch.Account, error)
	GetTwitchAccountByID(ctx context.Context, id string) (*twitch.Account, error)
	GetAccountTokenByID(ctx context.Context, id, accountType, rejectedAccessToken string) (string, error)
}

// Logger and Clock aliases keep dependencies readable.
type (
	Logger = platform.Logger
	Clock  = platform.Clock
)
