package defense

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

const (
	defaultWorkerLabel = "follow_defense"
	defaultBanReason   = "DimaBot follow defense attack mode"
)

// ProcessingConfig carries the three follow_defense.ts query bounds parsed
// from the worker environment.
type ProcessingConfig struct {
	QueueBatchSize         int
	FollowDataTTLSeconds   int64
	RecentRetentionSeconds int64
}

// DefaultProcessingConfig returns the baseline defaults and minimums applied
// by follow_defense.ts.
func DefaultProcessingConfig() ProcessingConfig {
	return ProcessingConfig{
		QueueBatchSize:         250,
		FollowDataTTLSeconds:   24 * 60 * 60,
		RecentRetentionSeconds: 300,
	}
}

// Service contains the follow-defense detection, expiry and summary rules.
type Service struct {
	store    Backend
	actions  ActionQueue
	baseline BaselineProvider
	logger   platform.Logger
	clock    platform.Clock
	config   ProcessingConfig
}

// NewService builds the follow-defense rules over local interfaces.
func NewService(store Backend, actions ActionQueue, baseline BaselineProvider, logger platform.Logger, clock platform.Clock, config ProcessingConfig) *Service {
	defaults := DefaultProcessingConfig()
	if config.QueueBatchSize < 25 {
		config.QueueBatchSize = defaults.QueueBatchSize
	}
	if config.FollowDataTTLSeconds < 3600 {
		config.FollowDataTTLSeconds = defaults.FollowDataTTLSeconds
	}
	if config.RecentRetentionSeconds < 60 {
		config.RecentRetentionSeconds = defaults.RecentRetentionSeconds
	}
	if clock == nil {
		clock = platform.RealClock{}
	}
	return &Service{
		store:    store,
		actions:  actions,
		baseline: baseline,
		logger:   logger,
		clock:    clock,
		config:   config,
	}
}

func (s *Service) nowMs() int64 {
	if s != nil && s.clock != nil {
		return s.clock.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

func (s *Service) log(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions) {
	if s == nil || s.logger == nil {
		return
	}
	_ = s.logger.Log(ctx, level, defaultWorkerLabel, message, fields, opt)
}
