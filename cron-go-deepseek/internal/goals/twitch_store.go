package goals

import (
	"context"
	"errors"
)

const twitchGoalsDocSuffix = ":twitchgoals"

func twitchGoalsDocID(channelID string) string {
	return channelID + twitchGoalsDocSuffix
}

func twitchVisibilitySignature(stored *StoredTwitchGoals, nowMs int64) string {
	visible := VisibleTwitchGoals(stored, nowMs)
	rows := make([]any, 0, len(visible))
	for _, goal := range visible {
		rows = append(rows, []any{
			goal.ID,
			float64(goal.Current),
			float64(goal.Target),
			goal.Description,
			string(goal.Status),
		})
	}
	return jsStringify(rows)
}

// ReadTwitchGoals reads the stored Twitch goals state (nil when never read).
func (c *Client) ReadTwitchGoals(ctx context.Context, channelID string) (*StoredTwitchGoals, error) {
	ctx = normalizeGoalContext(ctx)
	store, err := c.resolveStore(ctx, "twitch-goals")
	if err != nil {
		return nil, err
	}
	return c.readTwitchGoalsWithStore(ctx, store, channelID)
}

func (c *Client) readTwitchGoalsWithStore(ctx context.Context, store Store, channelID string) (*StoredTwitchGoals, error) {
	document, err := store.ReadTwitchState(ctx, twitchGoalsDocID(channelID))
	if err != nil {
		return nil, err
	}
	if document == nil {
		return nil, nil
	}
	return document.State, nil
}

// ApplyTwitchGoalEvent projects one channel.goal.* notification into the
// overlay_interactions Twitch goal state with compare-and-swap retries.
func (c *Client) ApplyTwitchGoalEvent(ctx context.Context, channelID, subscriptionType string, raw map[string]any, at, receipt string) error {
	ctx = normalizeGoalContext(ctx)
	next, err := ParseTwitchGoalEvent(subscriptionType, raw)
	if err != nil {
		return err
	}
	store, err := c.resolveStore(ctx, "overlay-interactions")
	if err != nil {
		return err
	}
	return c.applyTwitchGoalEventWithStore(ctx, store, channelID, next, at, receipt)
}

func (c *Client) applyTwitchGoalEventWithStore(
	ctx context.Context,
	store Store,
	channelID string,
	next TwitchGoalObservation,
	at, receipt string,
) error {
	id := twitchGoalsDocID(channelID)
	for attempt := 0; attempt < 12; attempt++ {
		old, err := store.ReadTwitchState(ctx, id)
		if err != nil {
			return err
		}
		var current *StoredTwitchGoals
		if old != nil {
			current = old.State
		}
		now := c.nowMs()
		reduced := ReduceTwitchGoalEvent(current, next, at, receipt, now)
		if reduced == nil {
			return nil
		}
		changed := twitchVisibilitySignature(current, now) != twitchVisibilitySignature(reduced, now)
		if old == nil {
			err := store.CreateTwitchState(ctx, id, 1, *reduced)
			if err != nil {
				if errors.Is(err, ErrDuplicateKey) {
					continue
				}
				return err
			}
			if changed {
				c.requestWidgetSessionRefresh(ctx, channelID)
			}
			return nil
		}
		updated, err := store.UpdateTwitchState(ctx, id, old.Revision, *reduced, old.Revision+1)
		if err != nil {
			return err
		}
		if !updated {
			continue
		}
		if changed {
			c.requestWidgetSessionRefresh(ctx, channelID)
		}
		return nil
	}
	return errors.New("Concurrent live state update; retry delivery")
}
