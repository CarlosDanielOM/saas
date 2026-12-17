package platform

import "context"

// Log destinations accepted by Logger.Log.
const (
	LogDestinationCache   = "cache"
	LogDestinationConsole = "console"
	LogDestinationBoth    = "both"

	LogPlatformDefault    = "twitch"
	LogChannelDefault     = "global"
	LogDestinationDefault = LogDestinationBoth
)

// Log levels matching the TypeScript logger.
const (
	LogLevelTrace = "trace"
	LogLevelDebug = "debug"
	LogLevelInfo  = "info"
	LogLevelWarn  = "warn"
	LogLevelError = "error"
	LogLevelFatal = "fatal"
)

// LogOptions selects the console and/or cache destination and the partition
// fields used for cache log keys. Empty fields use the baseline defaults:
// destination both, platform twitch.
type LogOptions struct {
	Destination string
	Platform    string
	ChannelID   string
}

// Logger records one structured log line. Implementations preserve the TS
// console JSON/fields and the 7-day cache key shape, and never persist or log
// bodies, query strings, headers, credentials, secrets or unbounded user text.
type Logger interface {
	Log(ctx context.Context, level, worker, message string, fields map[string]any, opt LogOptions) error
}
