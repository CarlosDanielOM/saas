package semanticmoderation

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/moderation"
	"dimacron/internal/platform"
)

// Dependencies are the bounded store and provider operations the worker
// service needs.
type Dependencies interface {
	ClaimPendingDecision(ctx context.Context, now time.Time) (*moderation.ModerationDecision, error)
	LoadOwner(ctx context.Context, channelID string) (*moderation.Owner, error)
	LoadSettings(ctx context.Context, channelID string) (*moderation.ChannelModerationSettings, error)
	IsAICreditsExhausted(ctx context.Context, channelID string) (bool, error)
	GetAICredits(ctx context.Context, owner *moderation.Owner, channelID string, timeout time.Duration) (moderation.AICredits, error)
	EvaluateSemantic(ctx context.Context, decision *moderation.ModerationDecision, model, broadcaster string) moderation.SemanticResult
	CompleteDecision(ctx context.Context, decision *moderation.ModerationDecision, result moderation.SemanticResult, price moderation.SemanticPriceResult, chargeStatus, externalID, customerID string, started, now time.Time) (bool, error)
	RecordLateScores(ctx context.Context, decision *moderation.ModerationDecision, result moderation.SemanticResult, started, now time.Time) error
	MarkDecisionUnavailable(ctx context.Context, decisionID string, started, now time.Time) error
	MaintainExpire(ctx context.Context, now time.Time) error
	ListPendingCharges(ctx context.Context) ([]*moderation.ModerationDecision, error)
	SendUsage(ctx context.Context, usage platform.AIUsage) (platform.Delivery, error)
	MarkChargeRecorded(ctx context.Context, decisionID string) error

	ExpireVariationJobs(ctx context.Context, now time.Time) error
	ClaimVariationJob(ctx context.Context, now time.Time) (*moderation.VariationJob, error)
	LoadVariationPlanTier(ctx context.Context, channelID string) (string, error)
	SavedVariations(ctx context.Context, channelID string, terms []string, priorRules []moderation.ModerationRule) (map[string]moderation.GeneratedVariation, error)
	GenerateVariations(ctx context.Context, terms []string, channelID string, timeout time.Duration) (moderation.GeneratedVariationsResult, error)
	PushProviderUsage(ctx context.Context, jobID, model string, usage map[string]any) error
	SaveVariationCache(ctx context.Context, channelID string, entry moderation.GeneratedVariation, model string, expiresAt time.Time) error
	CompleteVariationJob(ctx context.Context, job *moderation.VariationJob, entries []moderation.GeneratedVariation, now time.Time) error
	FailVariationJob(ctx context.Context, id, fromState, code string) error
	FindVariationJob(ctx context.Context, id string) (*moderation.VariationJob, error)
	ReserveFailedVariationJob(ctx context.Context, id string, deadline time.Time) (*moderation.VariationJob, error)
	CreateVariationJob(ctx context.Context, job moderation.VariationJob) (bool, error)
	ClaimVariationQuota(ctx context.Context, channelID string, missingWords int) (bool, error)
	SeedVariationJob(ctx context.Context, id string, entries []moderation.GeneratedVariation) error
}

// Service holds the moderation review, maintenance and variation decisions.
type Service struct {
	deps  Dependencies
	clock platform.Clock
	cfg   Config
}

// NewService builds a worker service over local dependencies.
func NewService(deps Dependencies, clock platform.Clock, cfg Config) *Service {
	if clock == nil {
		clock = platform.RealClock{}
	}
	return &Service{deps: deps, clock: clock, cfg: cfg}
}

// ProcessNextSemanticDecision claims one pending decision and completes it.
func (s *Service) ProcessNextSemanticDecision(ctx context.Context) (bool, error) {
	now := s.clock.Now()
	decision, err := s.deps.ClaimPendingDecision(ctx, now)
	if err != nil {
		return false, err
	}
	if decision == nil {
		return false, nil
	}
	started := s.clock.Now()
	if err := s.processClaimedDecision(ctx, decision, started); err != nil {
		if markErr := s.deps.MarkDecisionUnavailable(ctx, decision.ID, started, s.clock.Now()); markErr != nil {
			return true, markErr
		}
	}
	return true, nil
}

func (s *Service) processClaimedDecision(ctx context.Context, decision *moderation.ModerationDecision, started time.Time) error {
	spamProtection := moderation.IsSpamDecision(decision.RuleID, decision.ReviewSource)
	included := spamProtection && decision.ReviewSource == "first_message"
	owner, err := s.deps.LoadOwner(ctx, decision.ChannelID)
	if err != nil {
		return err
	}
	settings, err := s.deps.LoadSettings(ctx, decision.ChannelID)
	if err != nil {
		return err
	}
	result := moderation.FallbackResult("policy_changed")
	customerID := ""
	model := moderation.SemanticModel
	hasCredits := false
	creditStatus := "credits_unavailable"
	if moderation.SemanticPolicyActive(settings, decision) {
		tier := ""
		if owner != nil {
			tier = owner.PlanTier
		}
		paid := moderation.PaidModeration(tier)
		if !spamProtection && !paid {
			result = moderation.FallbackResult("plan_required")
		} else {
			if !included && owner != nil && paid && owner.PolarSHCustomerID != "" {
				exhausted, exhaustedErr := s.deps.IsAICreditsExhausted(ctx, decision.ChannelID)
				if exhaustedErr == nil {
					if exhausted {
						creditStatus = "quota_exhausted"
					} else {
						credits, creditsErr := s.deps.GetAICredits(ctx, owner, decision.ChannelID, s.cfg.CreditReadTimeout)
						if creditsErr == nil {
							hasCredits = credits.Available && credits.Status == "available" && credits.Balance > 0
							if credits.Status == "exhausted" {
								creditStatus = "quota_exhausted"
							}
						}
					}
				}
			}
			if spamProtection {
				model = moderation.ModerationModelForReview(decision.ReviewSource, tier, hasCredits)
			} else {
				model = moderation.SemanticModel
			}
			broadcaster := owner.BroadcasterName(decision.ChannelID)
			if !spamProtection && !hasCredits {
				result = moderation.FallbackResult(creditStatus)
			} else {
				result = s.deps.EvaluateSemantic(ctx, decision, model, broadcaster)
			}
		}
	}
	reviewed := result.Status == "completed" || result.Status == "uncertain"
	billable := hasCredits && !included && (model == moderation.SpamClassifierModel || !spamProtection) && reviewed
	var inputTokens int64
	if billable {
		inputTokens = result.InputTokens
	}
	price := moderation.SemanticPrice(inputTokens)
	tracked := included && reviewed && result.Cost > 0 && owner != nil && owner.PolarSHCustomerID != ""
	if billable || tracked {
		if owner != nil {
			customerID = owner.PolarSHCustomerID
		}
	}
	chargeStatus := "none"
	if price.Credits > 0 || tracked {
		chargeStatus = "pending"
	}
	externalID := "moderation:" + decision.ID
	now := s.clock.Now()
	modified, err := s.deps.CompleteDecision(ctx, decision, result, price, chargeStatus, externalID, customerID, started, now)
	if err != nil {
		return err
	}
	if !modified {
		return s.deps.RecordLateScores(ctx, decision, result, started, s.clock.Now())
	}
	return nil
}

// MaintainSemanticDecisions expires stale decisions and sends pending charges.
func (s *Service) MaintainSemanticDecisions(ctx context.Context) error {
	now := s.clock.Now()
	if err := s.deps.MaintainExpire(ctx, now); err != nil {
		return err
	}
	charges, err := s.deps.ListPendingCharges(ctx)
	if err != nil {
		return err
	}
	for _, decision := range charges {
		if decision == nil {
			continue
		}
		usage := moderation.ModerationUsageEvent(decision)
		delivery, sendErr := s.deps.SendUsage(ctx, usage)
		if sendErr != nil {
			continue
		}
		if !delivery.Recorded && !delivery.Queued {
			continue
		}
		if err := s.deps.MarkChargeRecorded(ctx, decision.ID); err != nil {
			return err
		}
	}
	return nil
}

// ProcessNextVariationJob claims and advances one variation generation job.
func (s *Service) ProcessNextVariationJob(ctx context.Context) (bool, error) {
	if err := s.deps.ExpireVariationJobs(ctx, s.clock.Now()); err != nil {
		return false, err
	}
	job, err := s.deps.ClaimVariationJob(ctx, s.clock.Now())
	if err != nil {
		return false, err
	}
	if job == nil {
		return false, nil
	}
	if runErr := s.runVariationJob(ctx, job); runErr != nil {
		code := variationErrorCode(runErr)
		if failErr := s.deps.FailVariationJob(ctx, job.ID, "processing", code); failErr != nil {
			return true, failErr
		}
	}
	return true, nil
}

func variationErrorCode(err error) string {
	if err == nil {
		return "invalid_generation"
	}
	switch err.Error() {
	case "plan_required", "generation_timeout", "generation_unavailable":
		return err.Error()
	default:
		return "invalid_generation"
	}
}

func (s *Service) runVariationJob(ctx context.Context, job *moderation.VariationJob) error {
	tier, err := s.deps.LoadVariationPlanTier(ctx, job.ChannelID)
	if err != nil {
		return err
	}
	if !moderation.PaidModeration(tier) {
		return errors.New("plan_required")
	}
	saved, err := s.deps.SavedVariations(ctx, job.ChannelID, job.Terms, nil)
	if err != nil {
		return err
	}
	if saved == nil {
		saved = map[string]moderation.GeneratedVariation{}
	}
	for _, entry := range job.Entries {
		saved[entry.Term] = entry
	}
	missing := make([]string, 0, len(job.Terms))
	for _, term := range job.Terms {
		if _, exists := saved[term]; !exists {
			missing = append(missing, term)
		}
	}
	chunkSize := s.cfg.VariationChunkSize
	if chunkSize <= 0 {
		chunkSize = variationChunkSize
	}
	for start := 0; start < len(missing); start += chunkSize {
		end := start + chunkSize
		if end > len(missing) {
			end = len(missing)
		}
		chunk := missing[start:end]
		remaining := job.Deadline.Sub(s.clock.Now())
		if remaining <= 0 {
			return errors.New("generation_timeout")
		}
		timeout := s.cfg.VariationMaxCall
		if timeout <= 0 {
			timeout = variationMaxCallTime
		}
		if remaining < timeout {
			timeout = remaining
		}
		result, generateErr := s.deps.GenerateVariations(ctx, chunk, job.ChannelID, timeout)
		if generateErr != nil {
			return generateErr
		}
		if err := s.deps.PushProviderUsage(ctx, job.ID, result.Model, result.Usage); err != nil {
			return err
		}
		if !s.clock.Now().Before(job.Deadline) {
			return errors.New("generation_timeout")
		}
		for _, entry := range result.Entries {
			saved[entry.Term] = entry
			expiresAt := s.clock.Now().Add(s.cfg.Retention)
			if err := s.deps.SaveVariationCache(ctx, job.ChannelID, entry, result.Model, expiresAt); err != nil {
				return err
			}
		}
	}
	entries := make([]moderation.GeneratedVariation, 0, len(job.Terms))
	for _, term := range job.Terms {
		entries = append(entries, saved[term])
	}
	return s.deps.CompleteVariationJob(ctx, job, entries, s.clock.Now())
}

// ResolveVariations validates or resolves stored generated variations.
func (s *Service) ResolveVariations(ctx context.Context, channelID string, terms []string, mode moderation.VariationMode, priorRules []moderation.ModerationRule, allowSpaces bool) (moderation.ModerationVariations, error) {
	if mode == moderation.VariationOff {
		return moderation.ModerationVariations{Mode: mode, AllowSpaces: moderation.BoolPtr(false), Entries: []moderation.GeneratedVariation{}}, nil
	}
	if mode == moderation.VariationCommon {
		entries := make([]moderation.GeneratedVariation, 0, len(terms))
		for _, term := range terms {
			built, err := moderation.BuildVariation(term, nil)
			if err != nil {
				return moderation.ModerationVariations{}, err
			}
			compiled, err := moderation.WithVariationSpacing(built, allowSpaces, moderation.VariationCommon)
			if err != nil {
				return moderation.ModerationVariations{}, err
			}
			entries = append(entries, compiled)
		}
		if err := moderation.ValidateVariations(entries, allowSpaces, moderation.VariationCommon); err != nil {
			return moderation.ModerationVariations{}, err
		}
		return moderation.ModerationVariations{Mode: mode, AllowSpaces: moderation.BoolPtr(allowSpaces), Entries: entries}, nil
	}
	saved, err := s.deps.SavedVariations(ctx, channelID, terms, priorRules)
	if err != nil {
		return moderation.ModerationVariations{}, err
	}
	rawEntries := make([]moderation.GeneratedVariation, 0, len(terms))
	for _, term := range terms {
		entry, ok := saved[moderation.VariationTerm(term)]
		if !ok {
			return moderation.ModerationVariations{}, &moderation.VariationError{Status: 409, Message: "Prepare broader variations for the changed words before saving"}
		}
		rawEntries = append(rawEntries, entry)
	}
	compiled := make([]moderation.GeneratedVariation, 0, len(rawEntries))
	for _, entry := range rawEntries {
		compiledEntry, compileErr := moderation.WithVariationSpacing(entry, allowSpaces, mode)
		if compileErr != nil {
			return moderation.ModerationVariations{}, compileErr
		}
		compiled = append(compiled, compiledEntry)
	}
	if err := moderation.ValidateVariations(compiled, allowSpaces, mode); err != nil {
		return moderation.ModerationVariations{}, err
	}
	return moderation.ModerationVariations{Mode: mode, AllowSpaces: moderation.BoolPtr(allowSpaces), Entries: compiled}, nil
}

// RequestVariationJob finds, reserves or creates one variation generation job.
func (s *Service) RequestVariationJob(ctx context.Context, channelID string, terms []string, priorRules []moderation.ModerationRule) (moderation.VariationJobView, error) {
	saved, err := s.deps.SavedVariations(ctx, channelID, terms, priorRules)
	if err != nil {
		return moderation.VariationJobView{}, err
	}
	allSaved := true
	savedEntries := make([]moderation.GeneratedVariation, 0, len(terms))
	for _, term := range terms {
		entry, ok := saved[term]
		if !ok {
			allSaved = false
			break
		}
		savedEntries = append(savedEntries, entry)
	}
	if allSaved {
		return moderation.VariationJobView{ID: "", State: "completed", Entries: savedEntries, Error: ""}, nil
	}
	id := moderation.VariationJobID(channelID, terms)
	existing, err := s.deps.FindVariationJob(ctx, id)
	if err != nil {
		return moderation.VariationJobView{}, err
	}
	if existing != nil && existing.State != "failed" {
		return moderation.ViewVariationJob(existing), nil
	}
	now := s.clock.Now()
	deadline := now.Add(s.cfg.VariationJobWindow)
	if existing != nil {
		reserved, reserveErr := s.deps.ReserveFailedVariationJob(ctx, id, deadline)
		if reserveErr != nil {
			return moderation.VariationJobView{}, reserveErr
		}
		if reserved == nil {
			current, findErr := s.deps.FindVariationJob(ctx, id)
			if findErr != nil {
				return moderation.VariationJobView{}, findErr
			}
			if current == nil {
				return moderation.VariationJobView{}, errors.New("variation job not found")
			}
			return moderation.ViewVariationJob(current), nil
		}
	} else {
		job := moderation.VariationJob{
			ID:             id,
			ChannelID:      channelID,
			Terms:          append([]string{}, terms...),
			State:          "reserved",
			Entries:        []moderation.GeneratedVariation{},
			Error:          "",
			Attempts:       variationJobAttempt,
			CreatedAt:      now,
			Deadline:       deadline,
			ExpiresAt:      now.Add(s.cfg.Retention),
			Model:          moderation.VariationModel,
			Version:        moderation.VariationVersion,
			ProviderUsage:  []any{},
			CreditsCharged: 0,
		}
		duplicate, createErr := s.deps.CreateVariationJob(ctx, job)
		if createErr != nil {
			return moderation.VariationJobView{}, createErr
		}
		if duplicate {
			current, findErr := s.deps.FindVariationJob(ctx, id)
			if findErr != nil {
				return moderation.VariationJobView{}, findErr
			}
			if current == nil {
				return moderation.VariationJobView{}, errors.New("variation job not found")
			}
			return moderation.ViewVariationJob(current), nil
		}
	}
	missingWords := 0
	for _, term := range terms {
		if _, ok := saved[term]; !ok {
			missingWords++
		}
	}
	allowed, err := s.deps.ClaimVariationQuota(ctx, channelID, missingWords)
	if err != nil {
		return moderation.VariationJobView{}, err
	}
	if !allowed {
		if failErr := s.deps.FailVariationJob(ctx, id, "reserved", "daily_limit"); failErr != nil {
			return moderation.VariationJobView{}, failErr
		}
		return moderation.VariationJobView{}, &moderation.VariationError{Status: 429, Message: "Daily variation-generation limit reached. Saved variations still work; try again tomorrow."}
	}
	seed := make([]moderation.GeneratedVariation, 0)
	for _, term := range terms {
		if entry, ok := saved[term]; ok {
			seed = append(seed, entry)
		}
	}
	if err := s.deps.SeedVariationJob(ctx, id, seed); err != nil {
		return moderation.VariationJobView{}, err
	}
	current, err := s.deps.FindVariationJob(ctx, id)
	if err != nil {
		return moderation.VariationJobView{}, err
	}
	if current == nil {
		return moderation.VariationJobView{}, errors.New("variation job not found")
	}
	return moderation.ViewVariationJob(current), nil
}
