package clips

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

// RecommendationStore is the clip recommendation/users persistence boundary.
type RecommendationStore interface {
	FindRecommendationByQueueJobID(ctx context.Context, queueJobID string) (*Recommendation, error)
	CreateRecommendation(ctx context.Context, rec *Recommendation) error
	SaveRecommendation(ctx context.Context, rec *Recommendation) error
	SetZeroCandidatesFailed(ctx context.Context, recommendationID, message string, completedAt time.Time) error
	MarkNotificationFailedIfUnsent(ctx context.Context, recommendationID, message string, nextRetryAt time.Time) error
	SetBillingFailed(ctx context.Context, recommendationID, message string, nextRetryAt time.Time) error
	FindAndMarkPreAnalysisFailed(ctx context.Context, recommendationID, message string, completedAt, nextRetryAt time.Time) (*Recommendation, error)
	CreateFailedRecommendation(ctx context.Context, rec *Recommendation) error
	UpdateLastAnalyzedAt(ctx context.Context, channelID string, now time.Time) error
}

// UserStore finds the channel owner's user document.
type UserStore interface {
	FindUserByChannelID(ctx context.Context, channelID string) (*User, error)
}

// AIClient is the OpenRouter boundary used by clip analysis.
type AIClient interface {
	AnalyzeVodAudioForClipMoments(ctx context.Context, input AudioAnalysisInput) ([]AudioCandidate, error)
	VerifyCandidateVideo(ctx context.Context, input VideoVerificationInput) (VideoVerificationResult, error)
}

// PreviewOperations uploads and deletes recommendation previews.
type PreviewOperations interface {
	UploadPreviewClip(ctx context.Context, channelID, recommendationID, candidateID, filePath string) (PreviewUpload, error)
	DeleteClipRecommendationPreviews(ctx context.Context, rec *Recommendation) error
}

// Notifier sends the completion notification for one recommendation.
type Notifier interface {
	SendClipCompletionNotification(ctx context.Context, rec *Recommendation, user *User, channelID, channel string) error
}

// WorkflowDependencies are the injected collaborators of Runner.
type WorkflowDependencies struct {
	Store    RecommendationStore
	Users    UserStore
	Billing  BillingOperations
	AI       AIClient
	Media    MediaOperations
	Previews PreviewOperations
	Notifier Notifier
	Log      platform.Logger
}

// Runner ports runVodClipRecommendationWorkflow. The exported function fields
// mirror the TypeScript dependency injection hooks.
type Runner struct {
	Deps           WorkflowDependencies
	Config         WorkflowConfig
	Clock          platform.Clock
	TempRoot       string
	NewWorkDirID   func() string
	NewRecordID    func() string
	Charge         func(ctx context.Context, rec *Recommendation, user *User, channelID string, verifyBalance bool) (string, error)
	DeletePreviews func(ctx context.Context, rec *Recommendation) error
	Notify         func(ctx context.Context, rec *Recommendation, user *User, channelID, channel string) error
	ReportError    func(ctx context.Context, message string, fields map[string]any, opt platform.LogOptions)
}

// NewRunner builds a runner with default hooks and configuration bounds.
func NewRunner(deps WorkflowDependencies, config WorkflowConfig) *Runner {
	if config.DownloadTimeout <= 0 {
		config.DownloadTimeout = 3 * time.Hour
	}
	if config.CommandTimeout <= 0 {
		config.CommandTimeout = 30 * time.Minute
	}
	if config.BillingRetryDelay <= 0 {
		config.BillingRetryDelay = 6 * time.Hour
	}
	if config.NotificationRetryDelay <= 0 {
		config.NotificationRetryDelay = time.Hour
	}
	runner := &Runner{
		Deps:         deps,
		Config:       config,
		NewWorkDirID: NewUUID,
		NewRecordID:  NewRecommendationID,
	}
	runner.Charge = runner.chargeCompletedRecommendation
	runner.DeletePreviews = func(ctx context.Context, rec *Recommendation) error {
		if runner.Deps.Previews == nil {
			return errors.New("clip preview operations are not configured")
		}
		return runner.Deps.Previews.DeleteClipRecommendationPreviews(ctx, rec)
	}
	runner.Notify = func(ctx context.Context, rec *Recommendation, user *User, channelID, channel string) error {
		if runner.Deps.Notifier == nil {
			return errors.New("clip notifier is not configured")
		}
		return runner.Deps.Notifier.SendClipCompletionNotification(ctx, rec, user, channelID, channel)
	}
	runner.ReportError = func(ctx context.Context, message string, fields map[string]any, opt platform.LogOptions) {
		runner.log(ctx, platform.LogLevelError, message, fields, opt)
	}
	return runner
}

func (r *Runner) now() time.Time { return ClockNow(r.Clock) }

func (r *Runner) newWorkDirID() string {
	if r.NewWorkDirID != nil {
		return r.NewWorkDirID()
	}
	return NewUUID()
}

func (r *Runner) newRecordID() string {
	if r.NewRecordID != nil {
		return r.NewRecordID()
	}
	return NewRecommendationID()
}

func (r *Runner) log(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions) {
	if r.Deps.Log == nil {
		return
	}
	_ = r.Deps.Log.Log(ensureContext(ctx), level, "clip_recommendations", message, fields, opt)
}

func (r *Runner) reportError(ctx context.Context, message string, fields map[string]any, opt platform.LogOptions) {
	if r.ReportError != nil {
		r.ReportError(ctx, message, fields, opt)
	}
}

func (r *Runner) assertActive(ctx context.Context, assert func(context.Context) error) error {
	if assert == nil {
		return nil
	}
	return assert(ctx)
}

// CalculateClipRecommendationCredits ports calculateClipRecommendationCredits.
func CalculateClipRecommendationCredits(durationMinutes float64) float64 {
	raw := JSOrNumber(durationMinutes, 0)
	minutes := math.Max(1, math.Ceil(raw))
	return ClipBaseCredits + math.Max(0, minutes-ClipBaseMinutes)*ClipExtraCreditsPerMinute
}

func normalizeValueField(value string) string {
	return NormalizeValue(value)
}

func normalizeDataValue(value any) string {
	return NormalizeValue(value)
}

func newRecommendationBase(now time.Time) *Recommendation {
	return &Recommendation{
		Channel:               "",
		SessionID:             "",
		StreamID:              "",
		VodID:                 "",
		Source:                "manual",
		Status:                "pending",
		RequestedBy:           "",
		ModelID:               "meta/muse-spark-1.2-contributor",
		VodDurationMinutes:    0,
		CostCredits:           0,
		BillingStatus:         "pending",
		ChargeError:           "",
		BillingAttemptCount:   0,
		NotificationStatus:    "not_required",
		NotificationError:     "",
		PreviewCleanupPending: false,
		PreviewCleanupError:   "",
		CandidateCount:        0,
		ApprovedCount:         0,
		ErrorMessage:          "",
		Candidates:            []Candidate{},
		CreatedAt:             now,
		UpdatedAt:             now,
	}
}

func buildCandidateDocument(r *Runner, candidate AudioCandidate, now time.Time) Candidate {
	return Candidate{
		ID:              r.newRecordID(),
		StartSeconds:    candidate.StartSeconds,
		EndSeconds:      candidate.EndSeconds,
		Reason:          candidate.Reason,
		AudioConfidence: candidate.Confidence,
		VideoApproved:   false,
		VideoWhy:        "",
		S3Key:           "",
		PreviewURL:      "",
		Status:          "pending",
		TwitchClipID:    "",
		CreatedAt:       now,
	}
}

func (r *Runner) updateLastAnalyzedAt(ctx context.Context, channelID string) {
	if r.Deps.Store == nil {
		return
	}
	if err := r.Deps.Store.UpdateLastAnalyzedAt(ctx, channelID, r.now()); err != nil {
		r.log(ctx, platform.LogLevelWarn, "Failed to update clip recommendation completion timestamp", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		}, platform.LogOptions{Destination: platform.LogDestinationConsole, ChannelID: channelID})
	}
}

func (r *Runner) chargeCompletedRecommendation(
	ctx context.Context,
	rec *Recommendation,
	user *User,
	channelID string,
	verifyBalance bool,
) (string, error) {
	attemptedAt := r.now()
	rec.BillingAttemptCount = math.Max(0, JSOrNumber(rec.BillingAttemptCount, 0)) + 1
	rec.BillingLastAttemptAt = TimePointer(attemptedAt)
	externalQueueID := rec.QueueJobID
	if externalQueueID == "" {
		externalQueueID = rec.ID
	}
	chargeErr := func() error {
		if r.Deps.Billing == nil {
			return errors.New("clip billing is not configured")
		}
		if err := r.Deps.Billing.ChargeCredits(ctx, user, channelID, rec.CostCredits,
			"vod_clip_recommendation", "clip-recommendation-charge:"+externalQueueID, verifyBalance); err != nil {
			return err
		}
		rec.BillingStatus = "charged"
		rec.ChargeError = ""
		chargedAt := r.now()
		rec.ChargedAt = &chargedAt
		rec.BillingNextRetryAt = nil
		return r.Deps.Store.SaveRecommendation(ctx, rec)
	}()
	if chargeErr == nil {
		return "", nil
	}
	message := chargeErr.Error()
	rec.BillingStatus = "failed"
	rec.ChargeError = doc.LimitRunes(message, 2000)
	nextRetry := attemptedAt.Add(r.Config.BillingRetryDelay)
	rec.BillingNextRetryAt = &nextRetry
	if saveErr := r.Deps.Store.SaveRecommendation(ctx, rec); saveErr != nil {
		return "", saveErr
	}
	return message, nil
}

// Run ports runVodClipRecommendationWorkflow.
func (r *Runner) Run(ctx context.Context, input WorkflowInput) (result WorkflowResult, retErr error) {
	ctx = ensureContext(ctx)
	channelID := normalizeValueField(input.ChannelID)
	vodURL := normalizeValueField(input.VodURL)
	modelID := ClipRecommendationModelID
	queueJobID := normalizeValueField(input.QueueJobID)
	workDirID := r.newWorkDirID()
	workDir := filepath.Join(r.TempRoot, "clip-recommendations-"+workDirID)
	if r.TempRoot == "" {
		workDir = filepath.Join(os.TempDir(), "clip-recommendations-"+workDirID)
	}
	var (
		recommendationObjectID string
		recommendation         *Recommendation
		analysisPersisted      bool
		workDirCreated         bool
	)

	if channelID == "" || vodURL == "" {
		return WorkflowResult{Error: true, Status: "failed", Message: "channelID and vodUrl are required"}, nil
	}

	defer func() {
		if workDirCreated {
			_ = os.RemoveAll(workDir)
		}
	}()

	// Normal-path try block. Early successful returns from recovery branches
	// return directly without entering catch.
	out, tryErr := func() (WorkflowResult, error) {
		if err := r.assertActive(ctx, input.AssertActive); err != nil {
			return WorkflowResult{}, err
		}
		if queueJobID != "" {
			found, err := r.Deps.Store.FindRecommendationByQueueJobID(ctx, queueJobID)
			if err != nil {
				return WorkflowResult{}, err
			}
			recommendation = found
			if recommendation != nil && recommendation.ChannelID != channelID {
				return WorkflowResult{
					Error: true, Status: "failed", Message: "Recommendation belongs to another channel", Retryable: boolPointer(false),
				}, nil
			}
			if input.RecoveryOnly && recommendation == nil {
				return WorkflowResult{
					Error: true, Status: "failed", Message: "Recovery recommendation no longer exists", Retryable: boolPointer(false),
				}, nil
			}
			if recommendation != nil {
				analysisPersisted = recommendation.AnalysisCompletedAt != nil && !recommendation.AnalysisCompletedAt.IsZero()
				recoveryAction := DecideClipRecommendationRecovery(RecoveryState{
					Status:              recommendation.Status,
					BillingStatus:       recommendation.BillingStatus,
					AnalysisCompletedAt: analysisPersisted,
					NotificationStatus:  recommendation.NotificationStatus,
				})
				recommendationObjectID = recommendation.ID
				recommendationIDPtr := recommendationObjectID
				if input.CleanupOnly {
					if recommendation.Status != "failed" || analysisPersisted || recommendation.BillingStatus == "charged" {
						return WorkflowResult{Error: false, Status: "completed", Message: "Preview cleanup is no longer required"}, nil
					}
					if err := r.assertActive(ctx, input.AssertActive); err != nil {
						return WorkflowResult{}, err
					}
					if err := r.DeletePreviews(ctx, recommendation); err != nil {
						return WorkflowResult{}, err
					}
					recommendation.PreviewCleanupPending = false
					recommendation.PreviewCleanupError = ""
					recommendation.PreviewCleanupNextRetryAt = nil
					if err := r.Deps.Store.SaveRecommendation(ctx, recommendation); err != nil {
						return WorkflowResult{}, err
					}
					return WorkflowResult{
						Error: false, Status: "failed", Message: "Failed analysis previews cleaned", RecommendationID: recommendationIDPtr,
					}, nil
				}
				if input.RecoveryOnly && !analysisPersisted {
					return WorkflowResult{
						Error: true, Status: "failed", Message: "Recovery cannot restart an incomplete analysis", Retryable: boolPointer(false),
					}, nil
				}
				if recoveryAction == RecoveryReturnCompleted {
					return WorkflowResult{
						Error:            false,
						Status:           "completed",
						Message:          "Clip recommendation job was already completed",
						RecommendationID: recommendationObjectID,
						CandidateCount:   intPointer(int(recommendation.CandidateCount)),
						ApprovedCount:    intPointer(int(recommendation.ApprovedCount)),
					}, nil
				}
				if recoveryAction == RecoveryRefuseCharged {
					return WorkflowResult{
						Error:            true,
						Status:           "failed",
						Message:          "Recommendation is charged without a completed analysis; refusing to repeat the charge",
						RecommendationID: recommendationObjectID,
						CandidateCount:   intPointer(int(recommendation.CandidateCount)),
						ApprovedCount:    intPointer(int(recommendation.ApprovedCount)),
						Retryable:        boolPointer(false),
						Phase:            "billing",
					}, nil
				}
				if recoveryAction == RecoveryRetryNotification {
					user, err := r.Deps.Users.FindUserByChannelID(ctx, channelID)
					if err != nil {
						return WorkflowResult{}, err
					}
					if user == nil {
						return WorkflowResult{}, errors.New("User not found for channel")
					}
					if err := r.assertActive(ctx, input.AssertActive); err != nil {
						return WorkflowResult{}, err
					}
					if err := r.Notify(ctx, recommendation, user, channelID, normalizeValueField(input.Channel)); err != nil {
						return WorkflowResult{}, err
					}
					return WorkflowResult{
						Error:            false,
						Status:           "completed",
						Message:          "Clip recommendation completion notification reconciled",
						RecommendationID: recommendationObjectID,
						CandidateCount:   intPointer(int(recommendation.CandidateCount)),
						ApprovedCount:    intPointer(int(recommendation.ApprovedCount)),
					}, nil
				}
				if recoveryAction == RecoveryRetryBilling {
					user, err := r.Deps.Users.FindUserByChannelID(ctx, channelID)
					if err != nil {
						return WorkflowResult{}, err
					}
					if user == nil {
						return WorkflowResult{}, errors.New("User not found for channel")
					}
					if err := r.assertActive(ctx, input.AssertActive); err != nil {
						return WorkflowResult{}, err
					}
					chargeError, err := r.Charge(ctx, recommendation, user, channelID, false)
					if err != nil {
						return WorkflowResult{}, err
					}
					if chargeError != "" {
						return WorkflowResult{
							Error:            true,
							Status:           "completed",
							Message:          "Clip analysis completed but billing failed: " + chargeError,
							RecommendationID: recommendationObjectID,
							CandidateCount:   intPointer(int(recommendation.CandidateCount)),
							ApprovedCount:    intPointer(int(recommendation.ApprovedCount)),
							Retryable:        boolPointer(true),
							Phase:            "billing",
						}, nil
					}
					r.updateLastAnalyzedAt(ctx, channelID)
					if err := r.assertActive(ctx, input.AssertActive); err != nil {
						return WorkflowResult{}, err
					}
					if err := r.Notify(ctx, recommendation, user, channelID, normalizeValueField(input.Channel)); err != nil {
						return WorkflowResult{}, err
					}
					return WorkflowResult{
						Error:            false,
						Status:           "completed",
						Message:          "Clip recommendation billing recovered",
						RecommendationID: recommendationObjectID,
						CandidateCount:   intPointer(int(recommendation.CandidateCount)),
						ApprovedCount:    intPointer(int(recommendation.ApprovedCount)),
					}, nil
				}

				// rerun-analysis
				if err := r.assertActive(ctx, input.AssertActive); err != nil {
					return WorkflowResult{}, err
				}
				if err := r.DeletePreviews(ctx, recommendation); err != nil {
					return WorkflowResult{}, err
				}
				recommendation.Status = "pending"
				recommendation.ErrorMessage = ""
				recommendation.BillingStatus = "pending"
				recommendation.ChargeError = ""
				recommendation.ChargedAt = nil
				recommendation.AnalysisCompletedAt = nil
				recommendation.BillingAttemptCount = 0
				recommendation.BillingLastAttemptAt = nil
				recommendation.BillingNextRetryAt = nil
				recommendation.CompletedAt = nil
				recommendation.StartedAt = nil
				recommendation.Candidates = []Candidate{}
				recommendation.CandidateCount = 0
				recommendation.ApprovedCount = 0
				recommendation.NotificationStatus = "pending"
				recommendation.NotificationError = ""
				recommendation.NotificationLastAttempt = nil
				recommendation.NotificationNextRetryAt = nil
				recommendation.NotifiedAt = nil
				recommendation.NotificationPayload = nil
				recommendation.PreviewCleanupPending = false
				recommendation.PreviewCleanupError = ""
				recommendation.PreviewCleanupNextRetryAt = nil
			}
		}

		if input.RecoveryOnly {
			return WorkflowResult{
				Error: true, Status: "failed", Message: "Recovery requires a completed keyed recommendation", Retryable: boolPointer(false),
			}, nil
		}

		durationMinutes := math.Max(1, math.Ceil(JSOrNumber(input.VodDurationMinutes, 0)))
		costCredits := CalculateClipRecommendationCredits(durationMinutes)
		if err := r.assertActive(ctx, input.AssertActive); err != nil {
			return WorkflowResult{}, err
		}
		if recommendation == nil {
			now := r.now()
			rec := newRecommendationBase(now)
			rec.ID = r.newRecordID()
			rec.ChannelID = channelID
			rec.Channel = normalizeValueField(input.Channel)
			rec.SessionID = normalizeValueField(input.SessionID)
			rec.StreamID = normalizeValueField(input.StreamID)
			rec.VodID = normalizeValueField(input.VodID)
			rec.VodURL = vodURL
			rec.Source = input.Source
			rec.Status = "pending"
			rec.RequestedBy = normalizeValueField(input.RequestedBy)
			rec.QueueJobID = queueJobID
			rec.ModelID = modelID
			rec.VodDurationMinutes = durationMinutes
			rec.CostCredits = costCredits
			rec.BillingStatus = "pending"
			rec.NotificationStatus = "pending"
			rec.Candidates = []Candidate{}
			if err := r.Deps.Store.CreateRecommendation(ctx, rec); err != nil {
				return WorkflowResult{}, err
			}
			recommendation = rec
			recommendationObjectID = rec.ID
		} else {
			recommendation.Channel = normalizeValueField(input.Channel)
			recommendation.SessionID = normalizeValueField(input.SessionID)
			recommendation.StreamID = normalizeValueField(input.StreamID)
			recommendation.VodID = normalizeValueField(input.VodID)
			recommendation.VodURL = vodURL
			recommendation.Source = input.Source
			recommendation.RequestedBy = normalizeValueField(input.RequestedBy)
			recommendation.ModelID = modelID
			recommendation.VodDurationMinutes = durationMinutes
			recommendation.CostCredits = costCredits
			if err := r.Deps.Store.SaveRecommendation(ctx, recommendation); err != nil {
				return WorkflowResult{}, err
			}
		}

		user, err := r.Deps.Users.FindUserByChannelID(ctx, channelID)
		if err != nil {
			return WorkflowResult{}, err
		}
		if user == nil {
			return WorkflowResult{}, errors.New("User not found for channel")
		}
		outputLanguage := NormalizeClipRecommendationLanguage(user.Language)
		if r.Deps.Billing == nil {
			return WorkflowResult{}, errors.New("clip billing is not configured")
		}
		if err := r.Deps.Billing.EnsureCreditsAvailable(ctx, user, channelID, costCredits); err != nil {
			return WorkflowResult{}, err
		}
		if err := r.assertActive(ctx, input.AssertActive); err != nil {
			return WorkflowResult{}, err
		}
		recommendation.Status = "processing"
		startedAt := r.now()
		recommendation.StartedAt = &startedAt
		if err := r.Deps.Store.SaveRecommendation(ctx, recommendation); err != nil {
			return WorkflowResult{}, err
		}

		if r.Deps.Media == nil || r.Deps.AI == nil || r.Deps.Previews == nil {
			return WorkflowResult{}, errors.New("clip workflow dependencies are not configured")
		}
		if err := os.MkdirAll(workDir, 0700); err != nil {
			return WorkflowResult{}, err
		}
		workDirCreated = true
		vodPath := filepath.Join(workDir, "vod.mp4")
		if err := r.Deps.Media.DownloadVod(ctx, vodURL, vodPath); err != nil {
			return WorkflowResult{}, err
		}
		totalSeconds, err := r.Deps.Media.MediaDuration(ctx, vodPath)
		if err != nil {
			return WorkflowResult{}, err
		}
		if totalSeconds < 5 {
			return WorkflowResult{}, &PermanentRequestError{Message: "The VOD is too short for a clip."}
		}
		windows, err := AudioWindows(totalSeconds)
		if err != nil {
			return WorkflowResult{}, err
		}
		discovered := make([]AudioCandidate, 0)
		audioPath := filepath.Join(workDir, "audio.mp3")
		for _, window := range windows {
			if err := r.assertActive(ctx, input.AssertActive); err != nil {
				return WorkflowResult{}, err
			}
			if err := r.Deps.Media.ExtractAudioSegment(ctx, vodPath, audioPath, window.Start, window.DurationSeconds); err != nil {
				return WorkflowResult{}, err
			}
			local, err := r.Deps.AI.AnalyzeVodAudioForClipMoments(ctx, AudioAnalysisInput{
				ChannelID:        channelID,
				RecommendationID: recommendationObjectID,
				DurationSeconds:  window.DurationSeconds,
				Language:         outputLanguage,
				AudioPath:        audioPath,
				CoreStartSeconds: window.CoreStartSeconds,
				CoreEndSeconds:   window.CoreEndSeconds,
				AssertActive:     input.AssertActive,
			})
			if err != nil {
				return WorkflowResult{}, err
			}
			for _, candidate := range local {
				discovered = append(discovered, ShiftCandidate(candidate, window.Start))
			}
			_ = os.Remove(audioPath)
		}

		audioCandidates := Shortlist(discovered, totalSeconds)
		candidateDocs := make([]Candidate, 0, len(audioCandidates))
		now := r.now()
		for _, candidate := range audioCandidates {
			candidateDocs = append(candidateDocs, buildCandidateDocument(r, candidate, now))
		}
		recommendation.Candidates = candidateDocs
		recommendation.CandidateCount = float64(len(candidateDocs))
		if err := r.assertActive(ctx, input.AssertActive); err != nil {
			return WorkflowResult{}, err
		}
		if err := r.Deps.Store.SaveRecommendation(ctx, recommendation); err != nil {
			return WorkflowResult{}, err
		}

		if len(audioCandidates) == 0 {
			message := "Audio analysis returned zero candidates. No credits were charged."
			if err := r.Deps.Store.SetZeroCandidatesFailed(ctx, recommendationObjectID, message, r.now()); err != nil {
				return WorkflowResult{}, err
			}
			r.log(ctx, platform.LogLevelWarn, "Audio analysis returned zero candidates", map[string]any{
				"channelID":        channelID,
				"recommendationID": recommendationObjectID,
				"segmentCount":     len(windows),
			}, platform.LogOptions{Destination: platform.LogDestinationBoth})
			return WorkflowResult{
				Error:            true,
				Status:           "failed",
				Message:          message,
				RecommendationID: recommendationObjectID,
				CandidateCount:   intPointer(0),
				ApprovedCount:    intPointer(0),
				Retryable:        boolPointer(false),
				Phase:            "analysis",
			}, nil
		}

		reviewPath := filepath.Join(workDir, "review.mp4")
		previewPath := filepath.Join(workDir, "preview.mp4")
		approvedCount := 0
		for index := range audioCandidates {
			if err := r.assertActive(ctx, input.AssertActive); err != nil {
				return WorkflowResult{}, err
			}
			candidate := audioCandidates[index]
			review := ReviewWindow(candidate, totalSeconds)
			if err := r.Deps.Media.RenderReviewWindow(ctx, vodPath, reviewPath, review.Start, review.DurationSeconds); err != nil {
				return WorkflowResult{}, err
			}
			verdict, err := r.Deps.AI.VerifyCandidateVideo(ctx, VideoVerificationInput{
				ChannelID:        channelID,
				RecommendationID: recommendationObjectID,
				DurationSeconds:  review.DurationSeconds,
				Language:         outputLanguage,
				VideoPath:        reviewPath,
				Candidate:        review.Candidate,
				AssertActive:     input.AssertActive,
			})
			if err != nil {
				return WorkflowResult{}, err
			}
			_ = os.Remove(reviewPath)
			docCandidate := &recommendation.Candidates[index]
			rangeStart := review.Start + verdict.StartSeconds
			rangeEnd := math.Min(totalSeconds, review.Start+verdict.EndSeconds)
			duplicate := false
			if verdict.Approved {
				for otherIndex := range recommendation.Candidates {
					other := &recommendation.Candidates[otherIndex]
					if otherIndex == index || !other.VideoApproved {
						continue
					}
					if DuplicateCut(other.StartSeconds, other.EndSeconds, rangeStart, rangeEnd) {
						duplicate = true
						break
					}
				}
			}
			docCandidate.VideoApproved = verdict.Approved && !duplicate
			if duplicate {
				if outputLanguage == LanguageSpanish {
					docCandidate.VideoWhy = "Este momento ya está incluido en otro clip."
				} else {
					docCandidate.VideoWhy = "This moment is already in another clip."
				}
			} else {
				docCandidate.VideoWhy = verdict.Why
			}
			if docCandidate.VideoApproved {
				docCandidate.Status = "approved"
			} else {
				docCandidate.Status = "rejected"
			}
			if docCandidate.VideoApproved {
				if verdict.Title != "" {
					docCandidate.Reason = verdict.Title
				}
				docCandidate.StartSeconds = rangeStart
				docCandidate.EndSeconds = rangeEnd
				if err := r.assertActive(ctx, input.AssertActive); err != nil {
					return WorkflowResult{}, err
				}
				if err := r.Deps.Media.CutVideoSegment(ctx, vodPath, previewPath, docCandidate.StartSeconds, docCandidate.EndSeconds); err != nil {
					return WorkflowResult{}, err
				}
				if err := r.assertActive(ctx, input.AssertActive); err != nil {
					return WorkflowResult{}, err
				}
				upload, err := r.Deps.Previews.UploadPreviewClip(ctx, channelID, recommendationObjectID, docCandidate.ID, previewPath)
				if err != nil {
					return WorkflowResult{}, err
				}
				docCandidate.S3Key = upload.Key
				docCandidate.PreviewURL = upload.URL
				approvedCount++
				_ = os.Remove(previewPath)
			}
			recommendation.ApprovedCount = float64(approvedCount)
			if err := r.assertActive(ctx, input.AssertActive); err != nil {
				return WorkflowResult{}, err
			}
			if err := r.Deps.Store.SaveRecommendation(ctx, recommendation); err != nil {
				return WorkflowResult{}, err
			}
		}

		completedAt := r.now()
		recommendation.Status = "completed"
		recommendation.AnalysisCompletedAt = &completedAt
		recommendation.CompletedAt = &completedAt
		recommendation.ApprovedCount = float64(approvedCount)
		if err := r.assertActive(ctx, input.AssertActive); err != nil {
			return WorkflowResult{}, err
		}
		if err := r.Deps.Store.SaveRecommendation(ctx, recommendation); err != nil {
			return WorkflowResult{}, err
		}
		analysisPersisted = true

		if err := r.assertActive(ctx, input.AssertActive); err != nil {
			return WorkflowResult{}, err
		}
		chargeError, err := r.Charge(ctx, recommendation, user, channelID, true)
		if err != nil {
			return WorkflowResult{}, err
		}
		if chargeError != "" {
			r.reportError(ctx, "VOD clip recommendation analysis completed but billing failed", map[string]any{
				"channelID":        channelID,
				"recommendationID": recommendationObjectID,
				"error":            chargeError,
			}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: channelID})
			return WorkflowResult{
				Error:            true,
				Status:           "completed",
				Message:          "Clip analysis completed but billing failed: " + chargeError,
				RecommendationID: recommendationObjectID,
				CandidateCount:   intPointer(len(audioCandidates)),
				ApprovedCount:    intPointer(approvedCount),
				Retryable:        boolPointer(true),
				Phase:            "billing",
			}, nil
		}

		r.updateLastAnalyzedAt(ctx, channelID)

		if err := r.assertActive(ctx, input.AssertActive); err != nil {
			return WorkflowResult{}, err
		}
		if err := r.Notify(ctx, recommendation, user, channelID, normalizeValueField(input.Channel)); err != nil {
			return WorkflowResult{}, err
		}

		r.log(ctx, platform.LogLevelInfo, "VOD clip recommendation workflow completed", map[string]any{
			"channelID":        channelID,
			"recommendationID": recommendationObjectID,
			"candidateCount":   len(audioCandidates),
			"approvedCount":    approvedCount,
			"costCredits":      costCredits,
		}, platform.LogOptions{Destination: platform.LogDestinationConsole, ChannelID: channelID})

		return WorkflowResult{
			Error:            false,
			Status:           "completed",
			Message:          "Clip recommendation workflow completed",
			RecommendationID: recommendationObjectID,
			CandidateCount:   intPointer(len(audioCandidates)),
			ApprovedCount:    intPointer(approvedCount),
		}, nil
	}()
	if tryErr == nil {
		return out, nil
	}

	// catch (error)
	if err := r.assertActive(ctx, input.AssertActive); err != nil {
		return WorkflowResult{}, err
	}
	message := tryErr.Error()
	analysisCompleted := analysisPersisted
	billingCompleted := recommendation != nil && recommendation.BillingStatus == "charged"
	if recommendationObjectID != "" && analysisCompleted && billingCompleted {
		nextRetry := r.now().Add(r.Config.NotificationRetryDelay)
		_ = r.Deps.Store.MarkNotificationFailedIfUnsent(ctx, recommendationObjectID,
			doc.LimitRunes(message, ClipNotificationErrorRunes), nextRetry)
	} else if recommendationObjectID != "" && analysisCompleted {
		nextRetry := r.now().Add(r.Config.BillingRetryDelay)
		_ = r.Deps.Store.SetBillingFailed(ctx, recommendationObjectID,
			doc.LimitRunes(message, ClipNotificationErrorRunes), nextRetry)
	} else if recommendationObjectID != "" {
		now := r.now()
		nextCleanup := now.Add(r.Config.NotificationRetryDelay)
		failed, err := r.Deps.Store.FindAndMarkPreAnalysisFailed(ctx, recommendationObjectID, message, now, nextCleanup)
		if err != nil {
			return WorkflowResult{}, err
		}
		if failed != nil {
			cleanup := func() error {
				if err := r.assertActive(ctx, input.AssertActive); err != nil {
					return err
				}
				if err := r.DeletePreviews(ctx, failed); err != nil {
					return err
				}
				failed.PreviewCleanupPending = false
				failed.PreviewCleanupError = ""
				failed.PreviewCleanupNextRetryAt = nil
				if err := r.assertActive(ctx, input.AssertActive); err != nil {
					return err
				}
				return r.Deps.Store.SaveRecommendation(ctx, failed)
			}()
			if cleanup != nil {
				if err := r.assertActive(ctx, input.AssertActive); err != nil {
					return WorkflowResult{}, err
				}
				failed.PreviewCleanupError = doc.LimitRunes(cleanup.Error(), ClipNotificationErrorRunes)
				if err := r.Deps.Store.SaveRecommendation(ctx, failed); err != nil {
					return WorkflowResult{}, err
				}
			}
		}
	} else {
		now := r.now()
		failedRec := newRecommendationBase(now)
		failedRec.ID = r.newRecordID()
		failedRec.ChannelID = channelID
		failedRec.Channel = normalizeValueField(input.Channel)
		failedRec.SessionID = normalizeValueField(input.SessionID)
		failedRec.StreamID = normalizeValueField(input.StreamID)
		failedRec.VodID = normalizeValueField(input.VodID)
		failedRec.VodURL = vodURL
		failedRec.Source = input.Source
		failedRec.Status = "failed"
		failedRec.RequestedBy = normalizeValueField(input.RequestedBy)
		failedRec.QueueJobID = queueJobID
		failedRec.ModelID = modelID
		failedRec.VodDurationMinutes = JSOrNumber(input.VodDurationMinutes, 0)
		failedRec.ErrorMessage = message
		failedRec.CompletedAt = &now
		_ = r.Deps.Store.CreateFailedRecommendation(ctx, failedRec)
	}

	r.reportError(ctx, "VOD clip recommendation workflow failed", map[string]any{
		"channelID": channelID,
		"error":     message,
	}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: channelID})

	if analysisCompleted {
		candidateCount := (*int)(nil)
		approvedCount := (*int)(nil)
		if recommendation != nil {
			candidateCount = intPointer(int(recommendation.CandidateCount))
			approvedCount = intPointer(int(recommendation.ApprovedCount))
		}
		phase := "billing"
		kind := "billing"
		if billingCompleted {
			phase = "notification"
			kind = "notification"
		}
		return WorkflowResult{
			Error:            true,
			Status:           "completed",
			Message:          fmt.Sprintf("Clip analysis completed but %s recovery failed: %s", kind, message),
			RecommendationID: recommendationObjectID,
			CandidateCount:   candidateCount,
			ApprovedCount:    approvedCount,
			Retryable:        boolPointer(true),
			Phase:            phase,
		}, nil
	}
	var permanent *PermanentRequestError
	retryable := !errors.As(tryErr, &permanent)
	return WorkflowResult{
		Error:     true,
		Status:    "failed",
		Message:   message,
		Retryable: boolPointer(retryable),
		Phase:     "analysis",
	}, nil
}
