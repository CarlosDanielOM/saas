package mediaoptimize

import (
	"context"
	"io"
	"time"

	"dimacron/internal/media"
)

// OptimizeQueue names the three Mongo claim queues from optimize_job.ts.
type OptimizeQueue string

const (
	QueueFresh     OptimizeQueue = "fresh"
	QueueBackfill  OptimizeQueue = "backfill"
	QueueExhausted OptimizeQueue = "exhausted"
)

// MediaOptimizeState mirrors the per-asset optimize subdocument. The worker
// reads attempts, reasons and pendingKeys from it and writes FinishedState.
type MediaOptimizeState struct {
	Status        string
	Version       int
	Reasons       []string
	Attempts      int
	NextAttemptAt *time.Time
	Claim         *string
	LeaseUntil    *time.Time
	PendingKeys   []string
	FailedKinds   []media.VariantKind
	LastError     *string
	UpdatedAt     time.Time
}

// FinishedState is the state a job writes on finish; claim and leaseUntil are
// always written as null by the store.
type FinishedState struct {
	Status        string
	Version       int
	Reasons       []string
	Attempts      int
	NextAttemptAt *time.Time
	PendingKeys   []string
	FailedKinds   []media.VariantKind
	LastError     *string
	UpdatedAt     time.Time
}

// ClaimedMedia is one leased media asset row.
type ClaimedMedia struct {
	ID        string
	S3Key     string
	FileName  string
	MimeType  string
	MediaType string
	Bytes     int64
	Claim     string
	Optimize  MediaOptimizeState
}

// MediaVariant is one published optimized copy stored in the asset's variants
// array.
type MediaVariant struct {
	Kind      media.VariantKind `json:"kind" bson:"kind"`
	Remux     bool              `json:"remux" bson:"remux"`
	S3Key     string            `json:"s3Key" bson:"s3Key"`
	MimeType  string            `json:"mimeType" bson:"mimeType"`
	Bytes     int64             `json:"bytes" bson:"bytes"`
	Width     float64           `json:"width" bson:"width"`
	Height    float64           `json:"height" bson:"height"`
	Alpha     bool              `json:"alpha" bson:"alpha"`
	Version   int               `json:"version" bson:"version"`
	CreatedAt time.Time         `json:"createdAt" bson:"createdAt"`
}

// DownloadResult is the storage download outcome needed by optimizeJob.
type DownloadResult string

const (
	Downloaded    DownloadResult = "downloaded"
	DownloadLarge DownloadResult = "too_large"
)

// OptimizeStore is the durable lease and state boundary.
type OptimizeStore interface {
	Claim(ctx context.Context, queue OptimizeQueue, token string, now time.Time) (*ClaimedMedia, error)
	Heartbeat(ctx context.Context, job *ClaimedMedia, now time.Time) (bool, error)
	TrackUpload(ctx context.Context, job *ClaimedMedia, key string, now time.Time) (bool, error)
	Finish(ctx context.Context, job *ClaimedMedia, state FinishedState, probe *media.Probe, variants *[]MediaVariant) (bool, error)
}

// OptimizeStorage is the object-store boundary.
type OptimizeStorage interface {
	// Download returns DownloadLarge for an advertised or streamed size over
	// maxInputBytes.
	Download(ctx context.Context, job *ClaimedMedia, path string) (DownloadResult, error)
	Upload(ctx context.Context, key, path string, variant MediaVariant) error
	Delete(ctx context.Context, keys []string) ([]string, error)
}

// SweepOutcome is one tombstone deletion sweep result.
type SweepOutcome struct {
	Events int
	Failed bool
}

// LogFunc receives bounded worker warning details.
type LogFunc func(ctx context.Context, message string, details any)

// OptimizeDependencies are the service's injected boundaries. Production wires
// media host/process/encode helpers and the Mongo/S3 adapters; tests provide
// isolated in-memory fakes.
type OptimizeDependencies struct {
	Store          OptimizeStore
	Storage        OptimizeStorage
	Directory      string
	ReadPressure   func(ctx context.Context) (media.HostPressure, error)
	SweepDeletions func(ctx context.Context, now time.Time) (SweepOutcome, error)
	Probe          func(ctx context.Context, path string, job *ClaimedMedia) (*media.Probe, error)
	Encode         func(ctx context.Context, input, output string, probe *media.Probe, copy media.VariantCopy) (*media.EncodedFile, error)
	Log            LogFunc
	Now            func() time.Time
	Monotonic      func() time.Duration
	Scheduler      Scheduler
	random         io.Reader
}

// PassResult is one bounded optimize pass result.
type PassResult struct {
	Events int
	Failed bool
}

func (d *OptimizeDependencies) log(ctx context.Context, message string, details any) {
	if d != nil && d.Log != nil {
		d.Log(ctx, message, details)
	}
}
