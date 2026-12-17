package commandai

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

func (d *Deps) rawVars() platform.Vars {
	if d != nil && d.Vars != nil {
		return d.Vars
	}
	return platform.OSVars{}
}

func (d *Deps) rawClock() platform.Clock {
	if d != nil && d.Clock != nil {
		return d.Clock
	}
	return platform.RealClock{}
}

func (d *Deps) now() timeNow {
	return timeNow{d.rawClock()}
}

// timeNow wraps platform.Clock so callers cannot accidentally lose nil safety.
type timeNow struct {
	clock platform.Clock
}

func (t timeNow) Time() time.Time {
	return t.clock.Now()
}

func (d *Deps) log(ctx context.Context, level, function, message string, fields map[string]any, destination, channelID string) {
	if d == nil || d.Log == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	merged := make(map[string]any, len(fields)+1)
	for key, value := range fields {
		merged[key] = value
	}
	if _, exists := merged["function"]; !exists && function != "" {
		merged["function"] = function
	}
	opt := platform.LogOptions{
		Destination: destination,
		ChannelID:   channelID,
	}
	if opt.Destination == "" {
		opt.Destination = platform.LogDestinationBoth
	}
	_ = d.Log.Log(ctx, level, "ast_parser", message, merged, opt)
}

func (d *Deps) debug(ctx context.Context, function, message string, fields map[string]any, destination, channelID string) {
	d.log(ctx, platform.LogLevelDebug, function, message, fields, destination, channelID)
}

func (d *Deps) logError(ctx context.Context, function, message string, fields map[string]any, destination, channelID string) {
	d.log(ctx, platform.LogLevelError, function, message, fields, destination, channelID)
}

func (d *Deps) logWarn(ctx context.Context, function, message string, fields map[string]any, destination, channelID string) {
	d.log(ctx, platform.LogLevelWarn, function, message, fields, destination, channelID)
}
