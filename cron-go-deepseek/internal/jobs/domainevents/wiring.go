package domainevents

import (
	"dimacron/internal/chatevents"
	"dimacron/internal/defenseevents"
	"dimacron/internal/domain"
	"dimacron/internal/gifts"
	"dimacron/internal/goals"
	"dimacron/internal/interactions"
	"dimacron/internal/platform"
	"dimacron/internal/polarevents"
	"dimacron/internal/streamevents"
	"dimacron/internal/widgets"
)

// buildHandlers constructs one concrete handler for every consumer in the
// domain-event registry. Each shared feature client is built once from env and
// reused by every handler that depends on it. Constructors are lazy: building
// the map performs no database, cache, HTTP or provider I/O.
func buildHandlers(env *platform.Env) map[string]domain.Handler {
	defense := defenseevents.New(env)
	stream := streamevents.New(env)
	goal := goals.New(env)
	widget := widgets.New(env)
	interaction := interactions.New(env)
	chat := chatevents.New(env)
	polar := polarevents.New(env)
	gift := gifts.New(env)

	return map[string]domain.Handler{
		"raid-history-v1":                 domain.NewRaidHistoryHandler(defense),
		"stream-timeline-v1":              domain.NewStreamTimelineHandler(stream),
		"channel-goals-v1":                domain.NewChannelGoalsHandler(goal),
		"goal-custom-contributions-v1":    domain.NewGoalCustomContributionsHandler(goal),
		"widget-actions-v1":               domain.NewWidgetActionsHandler(widget),
		"overlay-interactions-v1":         domain.NewOverlayInteractionsHandler(interaction),
		"follow-defense-v1":               domain.NewFollowDefenseHandler(defense),
		"stream-analytics-v1":             domain.NewStreamAnalyticsHandler(stream),
		"stream-operations-v1":            domain.NewStreamOperationsHandler(stream),
		"chat-announcements-v1":           domain.NewChatAnnouncementsHandler(chat),
		"account-health-notifications-v1": domain.NewAccountHealthNotificationsHandler(chat),
		"polar-plan-v1":                   domain.NewPolarPlanHandler(polar),
		"polar-credits-v1":                domain.NewPolarCreditsHandler(polar),
		"polar-rewards-v1":                domain.NewPolarRewardsHandler(polar),
		"polar-gifts-v1":                  domain.NewPolarGiftsHandler(gift),
	}
}
