package eventsub

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"dimacron/internal/doc"
)

const (
	defaultMissingGrace = 12 * time.Hour
	minimumMissingGrace = time.Minute
)

// ErrOwnershipLost is the exact cancellation error used when the worker's
// shouldContinue callback returns false.
var ErrOwnershipLost = errors.New("EventSub reconciliation cancelled because worker ownership was lost")

// ActiveChannels builds the ordered active-channel map from lean users
// documents with the exact baseline eligibility and name fallback.
func ActiveChannels(users []map[string]any) []Channel {
	ordered := make([]Channel, 0)
	index := make(map[string]int)
	for _, user := range users {
		for _, item := range arrayValues(doc.Get(user, "accounts")) {
			account := doc.Map(item)
			if account == nil {
				continue
			}
			if !jsTruthy(doc.Get(account, "type")) || doc.String(account, "type") != "twitch" {
				continue
			}
			if !jsTruthy(doc.Get(account, "actived")) || !jsTruthy(doc.Get(account, "has_permissions")) {
				continue
			}
			if !jsTruthy(doc.Get(account, "id")) {
				continue
			}
			id := jsStringValue(doc.Get(account, "id"))
			if id == "" {
				continue
			}
			name := jsStringValue(doc.Get(account, "name"))
			if name == "" {
				name = id
			}
			if existing, ok := index[id]; ok {
				ordered[existing].Name = name
				continue
			}
			index[id] = len(ordered)
			ordered = append(ordered, Channel{ID: id, Name: name})
		}
	}
	return ordered
}

func conditionMapForDocument(document map[string]any) map[string]any {
	condition := doc.Map(document, "condition")
	if condition == nil {
		return map[string]any{}
	}
	return condition
}

func localDocumentIDs(documents []map[string]any, excludeSubscriptionID string) []any {
	ids := make([]any, 0)
	for _, item := range documents {
		if excludeSubscriptionID != "" && doc.String(item, "id") == excludeSubscriptionID {
			continue
		}
		ids = append(ids, doc.Get(item, "_id"))
	}
	return ids
}

func ensureActive(ctx context.Context, options ReconcileOptions) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if options.ShouldContinue == nil {
		return nil
	}
	ok, err := options.ShouldContinue(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return ErrOwnershipLost
	}
	return nil
}

func listFailureMessage(result ListResult, fallback string) string {
	if result.Message != "" {
		return result.Message
	}
	if result.Error != "" {
		return result.Error
	}
	return fallback
}

func (c *Client) isRaidDeleted(ctx context.Context, channelID string, direction RaidDirection) (bool, error) {
	preferenceID := channelID + ":" + string(direction)
	return c.Store.RaidDeletedExists(ctx, preferenceID)
}

func (c *Client) shouldRepairRaid(ctx context.Context, channelID string, direction RaidDirection) (bool, error) {
	preferenceID := channelID + ":" + string(direction)
	preference, err := c.Store.RaidPreference(ctx, preferenceID)
	if err != nil {
		return false, err
	}
	if preference == nil {
		return direction == RaidIncoming, nil
	}
	deleted, ok := doc.Get(preference, "deleted").(bool)
	return !(ok && deleted), nil
}

func remoteHealthNow(c *Client) time.Time {
	return c.now()
}

func compareHealthyRemotes(left, right RemoteSubscription) bool {
	leftEnabled := left.Status == "enabled"
	rightEnabled := right.Status == "enabled"
	if leftEnabled != rightEnabled {
		return leftEnabled
	}
	leftTime, leftOK := parseDateValue(left.CreatedAt)
	rightTime, rightOK := parseDateValue(right.CreatedAt)
	if leftOK && rightOK {
		if leftTime.Before(rightTime) {
			return true
		}
		if rightTime.Before(leftTime) {
			return false
		}
	}
	return left.ID < right.ID
}

func legacyRemoteSet(remote RemoteSubscription, channel Channel) map[string]any {
	set := make(map[string]any)
	if remote.Raw != nil {
		for key, value := range remote.Raw {
			set[key] = value
		}
	} else {
		set["id"] = remote.ID
		set["status"] = remote.Status
		set["type"] = remote.Type
		set["version"] = remote.Version
		set["condition"] = remote.Condition
		set["created_at"] = remote.CreatedAt
		set["transport"] = remote.Transport
		set["cost"] = remote.Cost
	}
	set["channelID"] = channel.ID
	if channel.Name != "" {
		set["channel"] = channel.Name
	} else {
		set["channel"] = channel.ID
	}
	set["remote_missing_since"] = nil
	return set
}

func syncRemoteSet(remote RemoteSubscription, channel Channel, subscription SubscriptionType, preserved map[string]any) map[string]any {
	set := map[string]any{
		"id":         remote.ID,
		"status":     remote.Status,
		"type":       remote.Type,
		"version":    remote.Version,
		"condition":  remote.Condition,
		"created_at": remote.CreatedAt,
		"transport":  remote.Transport,
		"cost":       remote.Cost,
		"channel":    channel.Name,
		"channelID":  channel.ID,
	}
	for key, value := range subscription.Config {
		set[key] = value
	}
	for key, value := range preserved {
		set[key] = value
	}
	return set
}

func mergedSubscriptionConfig(subscription SubscriptionType, preserved map[string]any) map[string]any {
	config := make(map[string]any)
	for key, value := range subscription.Config {
		config[key] = value
	}
	for key, value := range preserved {
		config[key] = value
	}
	return config
}

// Reconcile mirrors reconcileEventsubs with the exact active-channel
// eligibility, remote matching, legacy bits migration, missing-grace recovery,
// duplicate/unhealthy cleanup, raid preference gating, circuit breaker and
// request pacing.
func (c *Client) Reconcile(ctx context.Context, options ReconcileOptions) (ReconciliationResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	result := ReconciliationResult{Errors: []string{}}
	if options.RequestDelay < 0 {
		options.RequestDelay = 0
	}
	if options.MissingGrace == 0 {
		options.MissingGrace = defaultMissingGrace
	}
	if options.MissingGrace < minimumMissingGrace {
		options.MissingGrace = minimumMissingGrace
	}

	users, err := c.Store.ActiveUsers(ctx)
	if err != nil {
		return result, err
	}
	channels := ActiveChannels(users)
	activeChannels := make(map[string]Channel, len(channels))
	for _, channel := range channels {
		activeChannels[channel.ID] = channel
	}
	result.ActiveChannels = len(activeChannels)

	if err := ensureActive(ctx, options); err != nil {
		return result, err
	}
	remoteResponse, err := c.GetEventsubs(ctx, "")
	if err != nil {
		return result, err
	}
	if remoteResponse.Error != "" || !remoteResponse.Complete || !remoteResponse.DataValid {
		return result, errors.New(listFailureMessage(remoteResponse, "Failed to list Twitch EventSub subscriptions"))
	}
	remoteSubscriptions := remoteResponse.Subscriptions

	managed := make([]RemoteSubscription, 0)
	for _, remote := range remoteSubscriptions {
		channelID := ResolveRemoteChannelID(remote)
		if _, active := activeChannels[channelID]; !active {
			continue
		}
		matched := false
		for _, subscription := range SubscriptionTypes {
			if subscription.Type == remote.Type && subscription.Version == remote.Version {
				matched = true
				break
			}
		}
		if !matched && !IsLegacyBitsEventType(remote.Type) {
			continue
		}
		managed = append(managed, remote)
	}
	unhealthyManaged := 0
	for _, remote := range managed {
		if !RemoteIsHealthy(remoteHealthNow(c), remote) {
			unhealthyManaged++
		}
	}
	if ShouldTripEventsubCircuitBreaker(len(managed), unhealthyManaged,
		options.CircuitBreakerRatio, options.CircuitBreakerMinCount) {
		return result, fmt.Errorf("EventSub reconciliation circuit breaker tripped: %d/%d managed subscriptions are unhealthy",
			unhealthyManaged, len(managed))
	}

	initialRemoteIDs := make([]string, 0, len(remoteSubscriptions))
	for _, subscription := range remoteSubscriptions {
		initialRemoteIDs = append(initialRemoteIDs, subscription.ID)
	}

	legacyChannels := make([]string, 0)
	legacySeen := make(map[string]bool)
	for _, remote := range remoteSubscriptions {
		if err := ensureActive(ctx, options); err != nil {
			return result, err
		}
		isLegacyBits := IsLegacyBitsEventType(remote.Type)
		if !isLegacyBits && remote.Type != CanonicalBitsEventType {
			continue
		}
		channelID := ResolveRemoteChannelID(remote)
		channel, active := activeChannels[channelID]
		if !active {
			continue
		}
		if isLegacyBits && !legacySeen[channelID] {
			legacySeen[channelID] = true
			legacyChannels = append(legacyChannels, channelID)
		}
		if _, err := c.Store.UpsertRemote(ctx, remote.ID, legacyRemoteSet(remote, channel)); err != nil {
			return result, err
		}
	}

	for _, channelID := range legacyChannels {
		if err := ensureActive(ctx, options); err != nil {
			return result, err
		}
		staleCanonical, err := c.Store.FindStaleCanonical(ctx, channelID, initialRemoteIDs)
		if err != nil {
			return result, err
		}
		if staleCanonical != nil {
			if err := c.Store.UpdateLegacyConfig(ctx, channelID, EventsubConfigFromDoc(staleCanonical)); err != nil {
				return result, err
			}
			if err := c.Store.DeleteByID(ctx, doc.String(staleCanonical, "id")); err != nil {
				return result, err
			}
		}
		migration, err := c.MigrateLegacyBitsEventsubs(ctx, channelID)
		if err != nil {
			return result, err
		}
		result.RemoteSubscriptionsRemoved += migration.RemovedLegacyCount
		if migration.CreatedCanonical {
			result.SubscriptionsCreated++
		}
		for _, migrationError := range migration.Errors {
			result.Errors = append(result.Errors, channelID+":bits-migration: "+migrationError)
		}
	}

	if len(legacyChannels) > 0 {
		remoteResponse, err = c.GetEventsubs(ctx, "")
		if err != nil {
			return result, err
		}
		if remoteResponse.Error != "" || !remoteResponse.Complete || !remoteResponse.DataValid {
			return result, errors.New(listFailureMessage(remoteResponse,
				"Failed to refresh Twitch EventSub subscriptions after bits migration"))
		}
		remoteSubscriptions = remoteResponse.Subscriptions
	}

	result.RemoteSubscriptions = len(remoteSubscriptions)
	activeChannelIDs := make([]string, 0, len(channels))
	for _, channel := range channels {
		activeChannelIDs = append(activeChannelIDs, channel.ID)
	}
	localSubscriptions, err := c.Store.FindLocalByChannelIDs(ctx, activeChannelIDs)
	if err != nil {
		return result, err
	}
	remoteIDSet := make(map[string]bool)
	for _, subscription := range remoteSubscriptions {
		if subscription.ID != "" {
			remoteIDSet[subscription.ID] = true
		}
	}
	awaitingMissingConfirmation := make(map[string]bool)
	now := c.now()
	for _, local := range localSubscriptions {
		if err := ensureActive(ctx, options); err != nil {
			return result, err
		}
		key := SubscriptionKey(doc.String(local, "type"), doc.String(local, "version"), conditionMapForDocument(local))
		localID := doc.String(local, "id")
		if remoteIDSet[localID] {
			if jsTruthy(doc.Get(local, "remote_missing_since")) {
				if err := c.Store.SetRemoteMissingSince(ctx, localID, nil); err != nil {
					return result, err
				}
			}
			continue
		}
		rawMissing := doc.Get(local, "remote_missing_since")
		missingTruthy := jsTruthy(rawMissing)
		var missingSince time.Time
		missingValid := false
		if missingTruthy {
			if parsed, ok := parseDateValue(rawMissing); ok {
				missingSince = parsed
				missingValid = true
			}
		}
		if !missingTruthy {
			if err := c.Store.SetRemoteMissingSince(ctx, localID, now); err != nil {
				return result, err
			}
			awaitingMissingConfirmation[key] = true
			continue
		}
		if missingValid && now.Sub(missingSince) < options.MissingGrace {
			if err := c.Store.SetRemoteMissingSince(ctx, localID, missingSince); err != nil {
				return result, err
			}
			awaitingMissingConfirmation[key] = true
			continue
		}
		var expected any
		if missingValid {
			expected = missingSince
		} else {
			expected = rawMissing
		}
		deleted, err := c.Store.DeleteMissingLocal(ctx, localID, expected)
		if err != nil {
			return result, err
		}
		if deleted > 0 {
			result.StaleLocalRemoved += int(deleted)
		}
	}

	currentLocalSubscriptions, err := c.Store.FindLocalByChannelIDs(ctx, activeChannelIDs)
	if err != nil {
		return result, err
	}
	combinedLocal := make([]map[string]any, 0, len(localSubscriptions)+len(currentLocalSubscriptions))
	combinedLocal = append(combinedLocal, localSubscriptions...)
	combinedLocal = append(combinedLocal, currentLocalSubscriptions...)
	localGroups := make(map[string][]map[string]any)
	localByKey := make(map[string]map[string]any)
	localScores := make(map[string]int)
	for _, local := range combinedLocal {
		key := SubscriptionKey(doc.String(local, "type"), doc.String(local, "version"), conditionMapForDocument(local))
		localGroups[key] = append(localGroups[key], local)
		_, hasSelected := localByKey[key]
		score := ConfigurationScore(local)
		if !hasSelected || score > localScores[key] {
			localByKey[key] = local
			localScores[key] = score
		}
	}

	remoteGroupKeys := make([]string, 0)
	remoteGroups := make(map[string][]RemoteSubscription)
	for _, remote := range remoteSubscriptions {
		key := SubscriptionKey(remote.Type, remote.Version, remote.Condition)
		if _, exists := remoteGroups[key]; !exists {
			remoteGroupKeys = append(remoteGroupKeys, key)
		}
		remoteGroups[key] = append(remoteGroups[key], remote)
	}

	healthyRemoteByKey := make(map[string]RemoteSubscription)
	remoteRemovalFailed := make(map[string]bool)
	for _, key := range remoteGroupKeys {
		if err := ensureActive(ctx, options); err != nil {
			return result, err
		}
		remotes := remoteGroups[key]
		if len(remotes) == 0 {
			continue
		}
		channelID := ResolveRemoteChannelID(remotes[0])
		if _, active := activeChannels[channelID]; !active {
			continue
		}
		expected := false
		for _, subscription := range SubscriptionTypes {
			expectedCondition := BuildExpectedEventsubCondition(subscription, channelID)
			if SubscriptionKey(subscription.Type, subscription.Version, expectedCondition) == key {
				expected = true
				break
			}
		}
		if !expected {
			continue
		}
		healthy := make([]RemoteSubscription, 0, len(remotes))
		for _, remote := range remotes {
			if RemoteIsHealthy(remoteHealthNow(c), remote) {
				healthy = append(healthy, remote)
			}
		}
		sort.SliceStable(healthy, func(i, j int) bool {
			return compareHealthyRemotes(healthy[i], healthy[j])
		})
		var selected *RemoteSubscription
		if len(healthy) > 0 {
			chosen := healthy[0]
			healthyRemoteByKey[key] = chosen
			selected = &chosen
		}
		for _, remote := range remotes {
			if selected != nil && remote.ID == selected.ID {
				continue
			}
			if err := ensureActive(ctx, options); err != nil {
				return result, err
			}
			unsubscribeResult, err := c.Unsubscribe(ctx, remote.ID)
			if err != nil {
				return result, err
			}
			if !unsubscribeResult.OK {
				remoteRemovalFailed[key] = true
				result.Errors = append(result.Errors,
					fmt.Sprintf("Failed to remove duplicate or unhealthy %s subscription %s", remote.Type, remote.ID))
			} else {
				result.RemoteSubscriptionsRemoved++
			}
		}
	}

	for _, channel := range channels {
		for _, subscription := range SubscriptionTypes {
			if err := ensureActive(ctx, options); err != nil {
				return result, err
			}
			condition := BuildExpectedEventsubCondition(subscription, channel.ID)
			key := SubscriptionKey(subscription.Type, subscription.Version, condition)
			remote, hasRemote := healthyRemoteByKey[key]
			if subscription.Type == "channel.raid" {
				direction := RaidDirectionOf(condition)
				deleted, err := c.isRaidDeleted(ctx, channel.ID, direction)
				if err != nil {
					return result, err
				}
				if deleted {
					continue
				}
				repair, err := c.shouldRepairRaid(ctx, channel.ID, direction)
				if err != nil {
					return result, err
				}
				if !repair {
					from := conditionString(condition, "from_broadcaster_user_id")
					if from == "" || !hasRemote || localByKey[key] == nil {
						continue
					}
				}
			}
			preservedConfig := EventsubConfigFromDoc(localByKey[key])
			if hasRemote {
				set := syncRemoteSet(remote, channel, subscription, preservedConfig)
				if _, err := c.Store.UpsertRemote(ctx, remote.ID, set); err != nil {
					return result, err
				}
				duplicateIDs := localDocumentIDs(localGroups[key], remote.ID)
				if len(duplicateIDs) > 0 {
					deleted, err := c.Store.DeleteManyByObjectIDs(ctx, duplicateIDs)
					if err != nil {
						return result, err
					}
					result.StaleLocalRemoved += int(deleted)
					delete(awaitingMissingConfirmation, key)
				}
				result.LocalSubscriptionsSynced++
				continue
			}
			if awaitingMissingConfirmation[key] {
				continue
			}
			if remoteRemovalFailed[key] {
				continue
			}
			config := mergedSubscriptionConfig(subscription, preservedConfig)
			subscribeResult, err := c.Subscribe(ctx, channel.ID, subscription.Type, subscription.Version,
				condition, config, SubscribeOptions{IgnoreExisting: true})
			if err != nil {
				return result, err
			}
			if subscribeResult.Error != nil {
				message := subscribeResult.Error.Message
				if message == "" {
					message = subscribeResult.Error.Error
				}
				result.Errors = append(result.Errors, fmt.Sprintf("%s:%s: %s", channel.ID, subscription.Type, message))
			} else {
				result.SubscriptionsCreated++
				staleIDs := localDocumentIDs(localGroups[key], "")
				if len(staleIDs) > 0 {
					deleted, err := c.Store.DeleteManyByObjectIDs(ctx, staleIDs)
					if err != nil {
						return result, err
					}
					result.StaleLocalRemoved += int(deleted)
				}
			}
			if options.RequestDelay > 0 {
				if err := c.sleep(ctx, options.RequestDelay); err != nil {
					return result, err
				}
			}
		}
	}

	return result, nil
}
