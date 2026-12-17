package dashboardactivity

import (
	"context"

	"dimacron/internal/activity"
)

// Store combines the dashboard activity, summary and insights persistence
// contracts used by the single worker process.
type Store interface {
	activity.DashboardActivityStore
	activity.DashboardSummaryStore
	activity.InsightsStore
}

// PassResult is one bounded dashboard-activity pass: projected/refreshed work
// count plus whether either queue has more due work right now.
type PassResult struct {
	Events int
	Ready  bool
}

// Service coordinates the three projections that share the dashboard worker.
type Service struct {
	store    Store
	catalog  activity.EmoteCatalog
	clock    activity.Clock
	config   Config
	NewOwner func() string
}

// NewService builds one dashboard activity service.
func NewService(store Store, catalog activity.EmoteCatalog, clock activity.Clock, config Config) *Service {
	return &Service{store: store, catalog: catalog, clock: clock, config: config}
}

// Pass runs projection, then the activity summary refresh, then the insights
// refresh, and only computes readiness when not in --once mode.
func (s *Service) Pass(ctx context.Context, once bool) (PassResult, error) {
	events, err := activity.ProjectDashboardActivityBatch(ctx, s.store, s.clock, s.config.BatchLimit, s.NewOwner)
	if err != nil {
		return PassResult{}, err
	}
	refreshedActivity, err := activity.RefreshDashboardActivityOnce(ctx, s.store, s.catalog, s.clock, s.NewOwner)
	if err != nil {
		return PassResult{}, err
	}
	refreshedInsights, err := activity.RefreshDashboardInsightsOnce(ctx, s.store, s.clock, s.NewOwner)
	if err != nil {
		return PassResult{}, err
	}
	if refreshedActivity {
		events++
	}
	if refreshedInsights {
		events++
	}
	ready := false
	if !once {
		ready, err = activity.DashboardActivityReady(ctx, s.store, activity.Now(s.clock).UTC())
		if err != nil {
			return PassResult{}, err
		}
		if !ready {
			ready, err = activity.DashboardInsightsReady(ctx, s.store, activity.Now(s.clock).UTC())
			if err != nil {
				return PassResult{}, err
			}
		}
	}
	return PassResult{Events: events, Ready: ready}, nil
}
