package interactions

import (
	"context"
)

// HypeTrainStateEntry is one stored live-state document with its top-level
// revision.
type HypeTrainStateEntry struct {
	Revision int              `json:"revision"`
	State    *StoredHypeTrain `json:"state"`
}

// AdBreakStateEntry is one stored live-state document with its top-level
// revision.
type AdBreakStateEntry struct {
	Revision int            `json:"revision"`
	State    *StoredAdBreak `json:"state"`
}

// ChannelLiveState mirrors channelLiveState: polls, predictions, hype train
// and ad break documents for one channel plus serverTime.
type ChannelLiveState struct {
	Poll       *InteractionState    `json:"poll"`
	Prediction *InteractionState    `json:"prediction"`
	HypeTrain  *HypeTrainStateEntry `json:"hypetrain"`
	AdBreak    *AdBreakStateEntry   `json:"adbreak"`
	ServerTime int64                `json:"serverTime"`
}

// ChannelLiveState reads the four live-state documents for one channel in one
// bounded query.
func (c *Client) ChannelLiveState(ctx context.Context, channel string) (*ChannelLiveState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.requireStore(); err != nil {
		return nil, err
	}
	ids := []string{
		channel + ":poll",
		channel + ":prediction",
		channel + ":hypetrain",
		channel + ":adbreak",
	}
	rows, err := c.store.FindMany(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]storedRow, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	state := &ChannelLiveState{ServerTime: c.now().UnixMilli()}
	if row, ok := byID[channel+":poll"]; ok {
		state.Poll = decodeInteractionState(row.State)
	}
	if row, ok := byID[channel+":prediction"]; ok {
		state.Prediction = decodeInteractionState(row.State)
	}
	if row, ok := byID[channel+":hypetrain"]; ok {
		var decoded *StoredHypeTrain
		if row.State != nil {
			decoded = decodeStoredHypeTrain(row.State)
		}
		state.HypeTrain = &HypeTrainStateEntry{Revision: row.Revision, State: decoded}
	}
	if row, ok := byID[channel+":adbreak"]; ok {
		var decoded *StoredAdBreak
		if row.State != nil {
			decoded = decodeStoredAdBreak(row.State)
		}
		state.AdBreak = &AdBreakStateEntry{Revision: row.Revision, State: decoded}
	}
	return state, nil
}

// InteractionSnapshot reads the channel's current poll and prediction states.
func (c *Client) InteractionSnapshot(ctx context.Context, channel string) (*InteractionSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.requireStore(); err != nil {
		return nil, err
	}
	rows, err := c.store.FindMany(ctx, []string{channel + ":poll", channel + ":prediction"})
	if err != nil {
		return nil, err
	}
	snapshot := &InteractionSnapshot{ServerTime: c.now().UnixMilli()}
	for _, row := range rows {
		if row.State == nil {
			continue
		}
		state := decodeInteractionState(row.State)
		if state == nil {
			continue
		}
		if snapshot.Poll == nil && state.Kind == InteractionKindPoll {
			snapshot.Poll = state
		}
		if snapshot.Prediction == nil && state.Kind == InteractionKindPrediction {
			snapshot.Prediction = state
		}
	}
	return snapshot, nil
}
