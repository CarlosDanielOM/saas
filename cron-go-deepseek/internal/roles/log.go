package roles

import "dimacron/internal/platform"

// logOptionsForChannel builds the log options used by the baseline role
// helpers, which pass channelId and destination 'both' for removal errors.
func logOptionsForChannel(channelID string) platform.LogOptions {
	return platform.LogOptions{
		Destination: platform.LogDestinationBoth,
		ChannelID:   channelID,
	}
}
