package streams

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/doc"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type streamAuthorizationRequiredError struct {
	message string
}

func (e *streamAuthorizationRequiredError) Error() string { return e.message }

func containsStringValue(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func requireSuccessful(result *OperationResult, benignTypes []string, operation string) error {
	if result == nil || !result.Error {
		return nil
	}
	if result.Type != "" && containsStringValue(benignTypes, result.Type) {
		return nil
	}
	detail := result.Message
	if detail == "" {
		detail = result.Type
	}
	if detail == "" {
		detail = "unknown error"
	}
	message := fmt.Sprintf("%s failed: %s", operation, detail)
	if result.Type == "auth_required" {
		return &streamAuthorizationRequiredError{message: message}
	}
	return errors.New(message)
}

type operationStep struct {
	name   string
	twitch bool
	run    func() error
}

// ApplyStreamOperationsDomainEvent mirrors applyStreamOperationsDomainEvent.
func ApplyStreamOperationsDomainEvent(ctx context.Context, event DomainEvent, operations OperationsDependencies) error {
	if event.Source == "twitch-eventsub-test" {
		return nil
	}
	if event.Type != "stream.started" && event.Type != "stream.ended" {
		return nil
	}
	rawEvent := doc.Map(event.Payload, "event")
	channelID := event.ChannelID
	if channelID == "" {
		return errors.New("Stream operations require a channel identity")
	}
	if operations == nil {
		return errors.New("Stream operations dependencies unavailable")
	}
	newer, err := operations.HasNewerLifecycleEvent(ctx, event)
	if err != nil {
		return err
	}
	if newer {
		return nil
	}
	progress, err := operations.ReadProgress(ctx, event)
	if err != nil {
		return err
	}
	if progress == nil {
		progress = map[string]StepOutcome{}
	}
	failures := make([]string, 0)
	var steps []operationStep
	if event.Type == "stream.started" {
		steps = []operationStep{
			{name: "timers", run: func() error { return operations.LoadChannelTimersIntoCache(ctx, channelID) }},
			{name: "editors", twitch: true, run: func() error {
				result, err := operations.GetChannelEditors(ctx, channelID, true)
				if err != nil {
					return err
				}
				return requireSuccessful(&result, nil, "Reconciling channel editors")
			}},
			{name: "admins", run: func() error { return operations.LoadChannelAdminsIntoCache(ctx, channelID) }},
			{name: "vips", twitch: true, run: func() error {
				result, err := operations.UnVIPExpiredUser(ctx, channelID, resolveString(rawEvent, "broadcaster_user_login"))
				if err != nil {
					return err
				}
				return requireSuccessful(result, []string{"no_vips_found"}, "Removing expired VIPs")
			}},
		}
	} else {
		steps = []operationStep{
			{name: "timers", run: func() error { return operations.UnloadChannelTimersFromCache(ctx, channelID) }},
			{name: "rewards", twitch: true, run: func() error {
				result, err := operations.ResetRedemptionCost(ctx, channelID)
				if err != nil {
					return err
				}
				return requireSuccessful(&result, []string{"channel_not_premium", "no_rewards_found"}, "Resetting redemption costs")
			}},
			{name: "sumimetro", run: func() error { return operations.ResetSumimetro(ctx, channelID) }},
			{name: "channel_cache", run: func() error { return operations.ClearChannelCache(ctx, channelID) }},
			{name: "speech", run: func() error { return operations.ClearSpeechFiles(ctx, channelID) }},
			{name: "history", run: func() error { return operations.ClearHistory(ctx, channelID) }},
			{name: "editors", twitch: true, run: func() error {
				result, err := operations.GetChannelEditors(ctx, channelID, true)
				if err != nil {
					return err
				}
				return requireSuccessful(&result, nil, "Reconciling channel editors")
			}},
			{name: "admins", run: func() error { return operations.LoadChannelAdminsIntoCache(ctx, channelID) }},
		}
	}

	for _, step := range steps {
		if outcome, ok := progress[step.name]; ok && (outcome.Status == "completed" || outcome.Status == "skipped") {
			continue
		}
		newer, err := operations.HasNewerLifecycleEvent(ctx, event)
		if err != nil {
			return err
		}
		if newer {
			return nil
		}
		var outcome StepOutcome
		stepErr := func() error {
			if step.twitch {
				reason, skip, err := operations.GetAuthSkipReason(ctx, channelID)
				if err != nil {
					return err
				}
				if skip {
					outcome = StepOutcome{Status: "skipped", Reason: reason, At: operations.Now()}
					return nil
				}
			}
			if err := step.run(); err != nil {
				return err
			}
			outcome = StepOutcome{Status: "completed", At: operations.Now()}
			return nil
		}()
		if stepErr != nil {
			message := doc.LimitRunes(stepErr.Error(), 8000)
			var skipReason string
			var authErr *streamAuthorizationRequiredError
			if errors.As(stepErr, &authErr) {
				skipReason = "auth_required: " + message
			}
			if step.twitch && skipReason == "" {
				// Refresh can revoke permissions while an operation is running.
				if reason, skip, lookupErr := operations.GetAuthSkipReason(ctx, channelID); lookupErr == nil && skip {
					skipReason = reason
				}
			}
			if skipReason != "" {
				outcome = StepOutcome{Status: "skipped", Reason: skipReason, At: operations.Now()}
			} else {
				outcome = StepOutcome{Status: "failed", Reason: message, At: operations.Now()}
				failures = append(failures, step.name+": "+message)
			}
		}
		if err := operations.WriteProgress(ctx, event, step.name, outcome); err != nil {
			return err
		}
	}
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "; "))
	}
	return nil
}

// EnqueueStreamOperationsReconciliation schedules current-state reconciliation.
func EnqueueStreamOperationsReconciliation(ctx context.Context, store OperationsReconciliationStore, channelID string) error {
	if store == nil {
		return errors.New("stream operations reconciliation store unavailable")
	}
	return store.EnqueueReconciliation(ctx, channelID, time.Now())
}

// serviceEnqueueStreamOperationsReconciliation uses the injected clock.
func (s *Service) enqueueOperationsReconciliation(ctx context.Context, store OperationsReconciliationStore, channelID string) error {
	if store == nil {
		return errors.New("stream operations reconciliation store unavailable")
	}
	return store.EnqueueReconciliation(ctx, channelID, s.now())
}

// ReconcileCurrentStreamOperations reconciles the current stream state after
// authorization, retaining successful step receipts and never replaying old
// lifecycle transitions.
func ReconcileCurrentStreamOperations(ctx context.Context, channelID string, revision int64, operations OperationsDependencies, currentStreamIsLive func(context.Context, string) (bool, error)) error {
	if operations == nil {
		return errors.New("Stream operations dependencies unavailable")
	}
	if currentStreamIsLive == nil {
		return errors.New("Current stream lookup unavailable")
	}
	now := operations.Now()
	event := DomainEvent{
		EventKey:  fmt.Sprintf("reauth:%s:%d", channelID, revision),
		ChannelID: channelID,
		ExpiresAt: now.Add(90 * 24 * time.Hour),
	}
	progress, err := operations.ReadProgress(ctx, event)
	if err != nil {
		return err
	}
	if progress == nil {
		progress = map[string]StepOutcome{}
	}
	failures := make([]string, 0)
	run := func(name string, twitch bool, effect func() error) error {
		if outcome, ok := progress[name]; ok && (outcome.Status == "completed" || outcome.Status == "skipped") {
			return nil
		}
		var outcome StepOutcome
		stepErr := func() error {
			if twitch {
				reason, skip, err := operations.GetAuthSkipReason(ctx, channelID)
				if err != nil {
					return err
				}
				if skip {
					outcome = StepOutcome{Status: "skipped", Reason: reason, At: operations.Now()}
					return nil
				}
			}
			if err := effect(); err != nil {
				return err
			}
			outcome = StepOutcome{Status: "completed", At: operations.Now()}
			return nil
		}()
		if stepErr != nil {
			message := doc.LimitRunes(stepErr.Error(), 8000)
			var skipReason string
			var authErr *streamAuthorizationRequiredError
			if errors.As(stepErr, &authErr) {
				skipReason = "auth_required: " + message
			}
			if twitch && skipReason == "" {
				if reason, skip, lookupErr := operations.GetAuthSkipReason(ctx, channelID); lookupErr == nil && skip {
					skipReason = reason
				}
			}
			if skipReason != "" {
				outcome = StepOutcome{Status: "skipped", Reason: skipReason, At: operations.Now()}
			} else {
				outcome = StepOutcome{Status: "failed", Reason: message, At: operations.Now()}
				failures = append(failures, name+": "+message)
			}
		}
		return operations.WriteProgress(ctx, event, name, outcome)
	}

	if err := run("admins", false, func() error { return operations.LoadChannelAdminsIntoCache(ctx, channelID) }); err != nil {
		return err
	}
	if err := run("editors", true, func() error {
		result, err := operations.GetChannelEditors(ctx, channelID, true)
		if err != nil {
			return err
		}
		return requireSuccessful(&result, nil, "Reconciling channel editors")
	}); err != nil {
		return err
	}

	streamErr := func() error {
		reason, skip, err := operations.GetAuthSkipReason(ctx, channelID)
		if err != nil {
			return err
		}
		if skip {
			if existing, ok := progress["stream"]; !ok || existing.Status != "skipped" {
				if err := operations.WriteProgress(ctx, event, "stream", StepOutcome{Status: "skipped", Reason: reason, At: operations.Now()}); err != nil {
					return err
				}
			}
			return nil
		}
		live, err := currentStreamIsLive(ctx, channelID)
		if err != nil {
			return err
		}
		name := "rewards"
		if live {
			name = "vips"
		}
		return run(name, true, func() error {
			if live {
				result, err := operations.UnVIPExpiredUser(ctx, channelID, "")
				if err != nil {
					return err
				}
				return requireSuccessful(result, []string{"no_vips_found"}, "Removing expired VIPs")
			}
			result, err := operations.ResetRedemptionCost(ctx, channelID)
			if err != nil {
				return err
			}
			return requireSuccessful(&result, []string{"channel_not_premium", "no_rewards_found"}, "Resetting redemption costs")
		})
	}()
	if streamErr != nil {
		failures = append(failures, "stream: "+doc.LimitRunes(streamErr.Error(), 8000))
	}
	if len(failures) > 0 {
		return errors.New(doc.LimitRunes(strings.Join(failures, "; "), 8000))
	}
	return nil
}

// RecoverStreamOperationsReconciliations processes at most ten due requests
// per pass; revision and lease fence acknowledgement.
func RecoverStreamOperationsReconciliations(ctx context.Context, store OperationsReconciliationStore, operations OperationsDependencies, currentStreamIsLive func(context.Context, string) (bool, error)) error {
	if store == nil {
		return errors.New("stream operations reconciliation store unavailable")
	}
	if operations == nil {
		return errors.New("Stream operations dependencies unavailable")
	}
	if currentStreamIsLive == nil {
		return errors.New("Current stream lookup unavailable")
	}
	for count := 0; count < 10; count++ {
		now := operations.Now()
		token := activity.NewUUID()
		row, err := store.ClaimReconciliation(ctx, now, token)
		if err != nil {
			return err
		}
		if row == nil {
			break
		}
		failure := ""
		if err := ReconcileCurrentStreamOperations(ctx, row.ID, row.Revision, operations, currentStreamIsLive); err != nil {
			failure = doc.LimitRunes(err.Error(), 8000)
		}
		matchNow := operations.Now()
		if failure != "" {
			nextAttemptAt := operations.Now().Add(60 * time.Second)
			if err := store.FailReconciliation(ctx, *row, token, failure, nextAttemptAt, matchNow); err != nil {
				return err
			}
		} else {
			if err := store.CompleteReconciliation(ctx, *row, token, matchNow); err != nil {
				return err
			}
		}
		if err := store.ClearReconciliationLease(ctx, row.ID, token); err != nil {
			return err
		}
	}
	return nil
}

type helixWithOptionsCaller interface {
	HelixWithOptions(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any, options twitch.HelixOptions) (platform.HelixResponse, error)
}

// executeHelixWithOptions uses the shared Twitch integration options boundary
// (retry wrapper behavior and OAuth diagnostics) whenever the injected client
// supports it. Direct-only platform.Twitch implementations keep direct fetch
// semantics without adding authentication side effects.
func executeHelixWithOptions(
	ctx context.Context,
	client platform.Twitch,
	auth platform.TwitchAuth,
	method, path string,
	query url.Values,
	body any,
	options twitch.HelixOptions,
) (platform.HelixResponse, error) {
	if caller, ok := client.(helixWithOptionsCaller); ok {
		return caller.HelixWithOptions(ctx, auth, method, path, query, body, options)
	}
	return client.Helix(ctx, auth, method, path, query, body)
}

// CurrentStreamIsLive mirrors currentStreamIsLive in
// stream_operations_events.ts: the app-auth streams lookup goes through
// executeHelixAppRequestWith401Retry (HelixWithOptions with default retry
// delays and reconcile_current_stream diagnostics). Direct-only Twitch
// implementations use Helix without retries.
func CurrentStreamIsLive(ctx context.Context, client platform.Twitch, channelID string) (bool, error) {
	if client == nil {
		return false, errors.New("Failed to get Twitch app token")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	auth := platform.TwitchAuth{Kind: platform.TwitchAuthApp}
	query := url.Values{}
	query.Set("user_id", channelID)
	options := twitch.HelixOptions{
		Operation:     "reconcile_current_stream",
		RequestURL:    "https://api.twitch.tv/helix/streams?" + query.Encode(),
		RequestMethod: http.MethodGet,
	}
	response, err := executeHelixWithOptions(reqCtx, client, auth, http.MethodGet, "streams", query, nil, options)
	if err != nil {
		// executeHelixAppRequestWith401Retry collapses header and request errors
		// into this baseline message.
		return false, errors.New("Failed to get Twitch app token")
	}
	if response.Status < 200 || response.Status >= 300 {
		return false, fmt.Errorf("Twitch streams lookup failed (%d)", response.Status)
	}
	var payload any
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		return false, err
	}
	data := doc.Array(payload, "data")
	if data == nil {
		return false, errors.New("Invalid Twitch streams response")
	}
	return len(data) > 0, nil
}

func (s *Service) currentStreamIsLive(ctx context.Context, channelID string) (bool, error) {
	if s == nil {
		return CurrentStreamIsLive(ctx, nil, channelID)
	}
	return CurrentStreamIsLive(ctx, s.deps.Twitch, channelID)
}

// ApplyStreamOperationsDomainEvent applies one lifecycle event with the
// service's configured operation dependencies.
func (s *Service) ApplyStreamOperationsDomainEvent(ctx context.Context, event DomainEvent) error {
	return ApplyStreamOperationsDomainEvent(ctx, event, s.deps.Operations)
}

// ReconcileCurrentStreamOperations reconciles one channel with service deps.
func (s *Service) ReconcileCurrentStreamOperations(ctx context.Context, channelID string, revision int64) error {
	return ReconcileCurrentStreamOperations(ctx, channelID, revision, s.deps.Operations, s.currentStreamIsLive)
}

// RecoverStreamOperationsReconciliations processes up to ten due reconciliations.
func (s *Service) RecoverStreamOperationsReconciliations(ctx context.Context) error {
	return RecoverStreamOperationsReconciliations(ctx, s.deps.Reconciliations, s.deps.Operations, s.currentStreamIsLive)
}

// EnqueueStreamOperationsReconciliation schedules current-state reconciliation.
func (s *Service) EnqueueStreamOperationsReconciliation(ctx context.Context, channelID string) error {
	return s.enqueueOperationsReconciliation(ctx, s.deps.Reconciliations, channelID)
}
