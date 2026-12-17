package clips

// ClipRecommendationRecoveryAction mirrors the TypeScript union.
type ClipRecommendationRecoveryAction string

const (
	RecoveryReturnCompleted   ClipRecommendationRecoveryAction = "return-completed"
	RecoveryRetryBilling      ClipRecommendationRecoveryAction = "retry-billing"
	RecoveryRetryNotification ClipRecommendationRecoveryAction = "retry-notification"
	RecoveryRerunAnalysis     ClipRecommendationRecoveryAction = "rerun-analysis"
	RecoveryRefuseCharged     ClipRecommendationRecoveryAction = "refuse-charged"
)

// RecoveryState is the subset of a recommendation that selects recovery work.
type RecoveryState struct {
	Status              string
	BillingStatus       string
	AnalysisCompletedAt bool
	NotificationStatus  string
}

// DecideClipRecommendationRecovery ports decideClipRecommendationRecovery.
func DecideClipRecommendationRecovery(state RecoveryState) ClipRecommendationRecoveryAction {
	if state.AnalysisCompletedAt &&
		state.BillingStatus == "charged" &&
		(state.NotificationStatus == "pending" || state.NotificationStatus == "failed") {
		return RecoveryRetryNotification
	}
	if state.Status == "completed" && (!state.AnalysisCompletedAt || state.BillingStatus == "charged") {
		return RecoveryReturnCompleted
	}
	if state.AnalysisCompletedAt && state.BillingStatus != "charged" {
		return RecoveryRetryBilling
	}
	if state.BillingStatus == "charged" {
		return RecoveryRefuseCharged
	}
	return RecoveryRerunAnalysis
}
