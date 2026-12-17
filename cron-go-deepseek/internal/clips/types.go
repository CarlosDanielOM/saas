// Package clips ports the shared VOD clip recommendation helpers from
// dimabot/src/utils/ai/clip_recommendations/. It contains no process entry
// points; the vod-clip-recommender job injects Mongo, Redis, S3, Twitch,
// OpenRouter, Polar, email, media and clock adapters.
package clips

import (
	"context"
	"time"
)

// Queue, job and model literals shared with the TypeScript implementation.
const (
	ClipRecommendationsQueueKey      = "cron:clip-recommendations:queue"
	ClipRecommendationsProcessingKey = "cron:clip-recommendations:processing"
	ClipRecommendationsDeadLetterKey = "cron:clip-recommendations:dead-letter"
	ClipRecommendationAnalysisJob    = "clip-recommendation-analysis"

	ClipAudioModelID          = "qwen/qwen3.8-omni-flash"
	ClipVideoModelID          = "meta/muse-ember-1.1"
	ClipRecommendationModelID = ClipAudioModelID + " + " + ClipVideoModelID

	ClipBaseCredits              = 2750
	ClipBaseMinutes              = 60
	ClipExtraCreditsPerMinute    = 50
	ClipCheckpointTTL            = 24 * time.Hour
	ClipMediaUploadLimit         = 7_900_000
	ClipNotificationErrorRunes   = 2000
	ClipOpenRouterTimeout        = 150 * time.Second
	ClipOpenRouterMaxTokens      = 4500
	ClipRecommendationCollection = "cliprecommendations"
	ClipConfigCollection         = "cliprecommendationconfigs"
	UsersCollection              = "users"
)

// AudioCandidate is one audio-discovered clip proposal.
type AudioCandidate struct {
	StartSeconds  float64 `json:"startSeconds" bson:"startSeconds"`
	PayoffSeconds float64 `json:"payoffSeconds" bson:"payoffSeconds"`
	EndSeconds    float64 `json:"endSeconds" bson:"endSeconds"`
	Reason        string  `json:"reason" bson:"reason"`
	Confidence    float64 `json:"confidence" bson:"confidence"`
}

// VideoVerificationResult is the final video verifier verdict.
type VideoVerificationResult struct {
	Approved     bool    `json:"approved" bson:"approved"`
	Why          string  `json:"why" bson:"why"`
	Title        string  `json:"title,omitempty" bson:"title,omitempty"`
	StartSeconds float64 `json:"startSeconds" bson:"startSeconds"`
	EndSeconds   float64 `json:"endSeconds" bson:"endSeconds"`
}

// NotificationPayload mirrors the persisted rendered email payload.
type NotificationPayload struct {
	From    string   `json:"from" bson:"from"`
	To      []string `json:"to" bson:"to"`
	Subject string   `json:"subject" bson:"subject"`
	HTML    string   `json:"html" bson:"html"`
	Text    string   `json:"text" bson:"text"`
}

// Candidate is one persisted clip recommendation candidate.
type Candidate struct {
	ID              string    `bson:"_id"`
	StartSeconds    float64   `bson:"startSeconds"`
	EndSeconds      float64   `bson:"endSeconds"`
	Reason          string    `bson:"reason"`
	AudioConfidence float64   `bson:"audioConfidence"`
	VideoApproved   bool      `bson:"videoApproved"`
	VideoWhy        string    `bson:"videoWhy"`
	S3Key           string    `bson:"s3Key"`
	PreviewURL      string    `bson:"previewUrl"`
	Status          string    `bson:"status"`
	TwitchClipID    string    `bson:"twitchClipID"`
	CreatedAt       time.Time `bson:"created_at"`
}

// Recommendation is one clip recommendation document. IDs are 24-hex
// ObjectID strings so callers can validate and format them natively.
type Recommendation struct {
	ID                        string               `bson:"_id"`
	ChannelID                 string               `bson:"channelID"`
	Channel                   string               `bson:"channel"`
	SessionID                 string               `bson:"sessionID"`
	StreamID                  string               `bson:"streamID"`
	VodID                     string               `bson:"vodID"`
	VodURL                    string               `bson:"vodUrl"`
	Source                    string               `bson:"source"`
	Status                    string               `bson:"status"`
	RequestedBy               string               `bson:"requestedBy"`
	QueueJobID                string               `bson:"queueJobID,omitempty"`
	ModelID                   string               `bson:"modelID"`
	VodDurationMinutes        float64              `bson:"vodDurationMinutes"`
	CostCredits               float64              `bson:"costCredits"`
	BillingStatus             string               `bson:"billingStatus"`
	ChargeError               string               `bson:"chargeError"`
	ChargedAt                 *time.Time           `bson:"chargedAt"`
	AnalysisCompletedAt       *time.Time           `bson:"analysisCompletedAt"`
	BillingAttemptCount       float64              `bson:"billingAttemptCount"`
	BillingLastAttemptAt      *time.Time           `bson:"billingLastAttemptAt"`
	BillingNextRetryAt        *time.Time           `bson:"billingNextRetryAt"`
	NotificationStatus        string               `bson:"notificationStatus"`
	NotificationPayload       *NotificationPayload `bson:"notificationPayload,omitempty"`
	NotificationError         string               `bson:"notificationError"`
	NotificationLastAttempt   *time.Time           `bson:"notificationLastAttemptAt"`
	NotificationNextRetryAt   *time.Time           `bson:"notificationNextRetryAt"`
	NotifiedAt                *time.Time           `bson:"notifiedAt"`
	PreviewCleanupPending     bool                 `bson:"previewCleanupPending"`
	PreviewCleanupError       string               `bson:"previewCleanupError"`
	PreviewCleanupNextRetryAt *time.Time           `bson:"previewCleanupNextRetryAt"`
	CandidateCount            float64              `bson:"candidateCount"`
	ApprovedCount             float64              `bson:"approvedCount"`
	ErrorMessage              string               `bson:"errorMessage"`
	Candidates                []Candidate          `bson:"candidates"`
	StartedAt                 *time.Time           `bson:"startedAt"`
	CompletedAt               *time.Time           `bson:"completedAt"`
	CreatedAt                 time.Time            `bson:"created_at"`
	UpdatedAt                 time.Time            `bson:"updated_at"`
}

// UserAccount is one embedded streaming account on a user document.
type UserAccount struct {
	Type  string
	ID    string
	Name  string
	Email string
}

// User is the selected subset of a users document needed by the clip worker.
type User struct {
	Name            string
	Email           string
	Language        string
	PolarCustomerID string
	PlanTier        string
	PlanEventAt     *time.Time
	PlanEventKey    string
	Accounts        []UserAccount
}

// SendResult mirrors sendRenderedEmail's { error, message } result.
type SendResult struct {
	Error   bool
	Message string
}

// PreviewUpload is the stored preview key and public URL.
type PreviewUpload struct {
	Key string
	URL string
}

// WorkflowInput mirrors RunVodClipRecommendationInput.
type WorkflowInput struct {
	ChannelID          string
	Channel            string
	SessionID          string
	StreamID           string
	VodID              string
	VodURL             string
	Source             string
	RequestedBy        string
	QueueJobID         string
	VodDurationMinutes float64
	RecoveryOnly       bool
	CleanupOnly        bool
	AssertActive       func(context.Context) error
}

// WorkflowConfig holds the runner's environment-derived timeouts and retry
// delays.
type WorkflowConfig struct {
	DownloadTimeout        time.Duration
	CommandTimeout         time.Duration
	BillingRetryDelay      time.Duration
	NotificationRetryDelay time.Duration
}

// WorkflowResult mirrors RunVodClipRecommendationResult. Optional numeric and
// retryable fields stay pointers so omitted values remain distinguishable.
type WorkflowResult struct {
	Error            bool   `json:"error"`
	Status           string `json:"status"`
	Message          string `json:"message"`
	RecommendationID string `json:"recommendationID,omitempty"`
	CandidateCount   *int   `json:"candidateCount,omitempty"`
	ApprovedCount    *int   `json:"approvedCount,omitempty"`
	Retryable        *bool  `json:"retryable,omitempty"`
	Phase            string `json:"phase,omitempty"`
}

// NewRecommendationID returns a MongoDB ObjectID hex string.
func NewRecommendationID() string {
	return newObjectIDHex()
}

// CloneJobData returns a shallow copy of the queue data map.
func CloneJobData(data map[string]any) map[string]any {
	if data == nil {
		return nil
	}
	out := make(map[string]any, len(data))
	for key, value := range data {
		out[key] = value
	}
	return out
}

func intPointer(value int) *int { return &value }

func boolPointer(value bool) *bool { return &value }

func stringPointer(value string) *string { return &value }
