package eventsub

import (
	"context"

	"dimacron/internal/doc"
)

// MigrateLegacyBitsEventsubs mirrors migrateLegacyBitsEventsubs: it merges
// custom bits configuration into the canonical subscription, creates it when
// missing, and removes legacy subscriptions.
func (c *Client) MigrateLegacyBitsEventsubs(ctx context.Context, channelID string) (BitsMigrationResult, error) {
	result := BitsMigrationResult{Errors: []string{}}
	canonical, err := c.Store.FindOneLocal(ctx, channelID, CanonicalBitsEventType)
	if err != nil {
		return result, err
	}
	legacy, err := c.Store.FindLocalByType(ctx, channelID, LegacyBitsEventTypes)
	if err != nil {
		return result, err
	}
	result.CanonicalEventsub = canonical
	result.HadCanonicalBefore = canonical != nil
	result.HadLegacyBefore = len(legacy) > 0
	if len(legacy) == 0 {
		return result, nil
	}

	legacyMaps := make([]map[string]any, 0, len(legacy))
	for _, item := range legacy {
		legacyMaps = append(legacyMaps, item)
	}
	mergedConfig := BuildBitsEventsubConfig(canonical, legacyMaps)
	currentCanonical := canonical

	if canonical == nil {
		createResult, err := c.Subscribe(ctx, channelID, CanonicalBitsEventType, "1",
			map[string]any{"broadcaster_user_id": channelID}, mergedConfig, SubscribeOptions{})
		if err != nil {
			return result, err
		}
		if createResult.Error != nil {
			message := createResult.Error.Message
			if message == "" {
				message = createResult.Error.Error
			}
			if message == "" {
				message = "Failed to create canonical bits eventsub"
			}
			result.Errors = append(result.Errors, message)
			return result, nil
		}
		currentCanonical, err = c.Store.FindOneLocal(ctx, channelID, CanonicalBitsEventType)
		if err != nil {
			return result, err
		}
		result.CreatedCanonical = true
	} else if len(mergedConfig) > 0 {
		updated, err := c.Store.UpdateByObjectID(ctx, doc.Get(canonical, "_id"), mergedConfig)
		if err != nil {
			return result, err
		}
		if updated != nil {
			currentCanonical = updated
		}
	}

	for _, legacyEventsub := range legacy {
		legacyID := doc.String(legacyEventsub, "id")
		unsubscribeResult, err := c.Unsubscribe(ctx, legacyID)
		if err != nil {
			return result, err
		}
		if !unsubscribeResult.OK {
			result.Errors = append(result.Errors, "Failed to remove "+doc.String(legacyEventsub, "type"))
			continue
		}
		result.RemovedLegacyCount++
	}
	result.CanonicalEventsub = currentCanonical
	return result, nil
}
