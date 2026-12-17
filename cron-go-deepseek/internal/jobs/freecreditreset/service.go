package freecreditreset

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

var errStopPass = errors.New("free credit reset pass stopped")

// Account is one embedded streaming account on a user document.
type Account struct {
	Type string
	ID   string
}

// User is the selected subset of a users document needed by one reset pass.
type User struct {
	ID              any
	PolarCustomerID string
	CreatedAt       time.Time
	Accounts        []Account
	FreeCreditReset *billing.FreeResetRecord
}

// GrantRequest mirrors grantPolarAiCredits options used by the worker.
type GrantRequest struct {
	CustomerID string
	ChannelID  string
	Credits    int64
	Reason     string
	ExternalID string
	Source     string
	AdminLogin string
}

// GrantResult mirrors the {error, message} result shape.
type GrantResult struct {
	Error   bool
	Message string
}

// UserStore is the users collection surface used by the worker.
type UserStore interface {
	FindBatch(ctx context.Context, lastID any, limit int64, now time.Time) ([]User, error)
	InitializeBaseline(ctx context.Context, user User, period billing.FreeCreditPeriod, externalID string, now time.Time) (bool, error)
	ClaimReset(ctx context.Context, user User, period billing.FreeCreditPeriod, credits int64, externalID string, now time.Time) (bool, error)
	CompleteZero(ctx context.Context, user User, externalID string, now time.Time) error
	ExistsPendingGrant(ctx context.Context, user User, externalID string) (bool, error)
	CompleteGrant(ctx context.Context, user User, externalID string, at time.Time) (bool, error)
}

// UsageReader reads one closed anniversary period's used credits from Polar.
type UsageReader interface {
	ReadFreeResetUsage(ctx context.Context, input billing.FreeResetUsageInput, now time.Time) (int64, error)
}

// CreditGranter sends the idempotent Polar credit grant.
type CreditGranter interface {
	GrantCredits(ctx context.Context, request GrantRequest) GrantResult
}

// CacheCleaner clears the three cached credit keys after a completed grant.
type CacheCleaner interface {
	ClearCreditsCache(ctx context.Context, channelID string) error
}

// Lease is the worker lock surface backed by the shared Redis lease helpers.
type Lease interface {
	Acquire(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
	Renew(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
	Release(ctx context.Context, key, token string) error
}

// Clock is the time source used by the service and its lease heartbeat.
type Clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

// Logger records structured worker logs.
type Logger interface {
	Log(ctx context.Context, level, message string, fields map[string]any)
}

// Dependencies are the bounded collaborators of one worker run.
type Dependencies struct {
	Users   UserStore
	Usage   UsageReader
	Credits CreditGranter
	Cache   CacheCleaner
	Lease   Lease
	Clock   Clock
	Logger  Logger
}

// Counters are the scan summary fields logged by the TS worker.
type Counters struct {
	Examined    int
	Initialized int
	Granted     int
	Zero        int
	Skipped     int
	Failed      int
}

// Service contains the bounded scan decisions over local interfaces.
type Service struct {
	cfg  Config
	deps Dependencies
}

func NewService(deps Dependencies, cfg Config) *Service {
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 100
	}
	if cfg.LockKey == "" {
		cfg.LockKey = defaultKey
	}
	if cfg.LockTTL <= 0 {
		cfg.LockTTL = 30 * time.Minute
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 5 * time.Second
	}
	return &Service{cfg: cfg, deps: deps}
}

// Pass runs one locked scan over free users with a Polar customer ID.
func (s *Service) Pass(ctx context.Context) (Counters, error) {
	now := s.now()
	owner := fmt.Sprintf("%d-%d", os.Getpid(), now.UnixMilli())
	acquired, err := s.deps.Lease.Acquire(ctx, s.cfg.LockKey, owner, s.cfg.LockTTL)
	if err != nil {
		return Counters{}, err
	}
	if !acquired {
		return Counters{}, nil
	}
	heartbeat := newLeaseGuard(s.deps.Clock, s.deps.Lease, s.cfg.LockKey, owner, s.cfg.LockTTL, s.cfg.Heartbeat)
	heartbeat.start()
	counters, scanErr := s.scan(ctx, heartbeat)
	heartbeat.stop()
	releaseCtx, cancel := context.WithTimeout(context.Background(), releaseBound)
	releaseErr := s.deps.Lease.Release(releaseCtx, s.cfg.LockKey, owner)
	cancel()
	if scanErr != nil {
		return counters, scanErr
	}
	if releaseErr != nil {
		return counters, releaseErr
	}
	return counters, nil
}

func (s *Service) scan(ctx context.Context, heartbeat *leaseGuard) (Counters, error) {
	var counters Counters
	var lastID any
	for {
		if ctx.Err() != nil || heartbeat.lost() {
			break
		}
		now := s.now()
		users, err := s.deps.Users.FindBatch(ctx, lastID, s.cfg.BatchSize, now)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			return counters, err
		}
		if len(users) == 0 {
			break
		}
		stopped := false
		for _, user := range users {
			if ctx.Err() != nil || heartbeat.lost() {
				stopped = true
				break
			}
			counters.Examined++
			err := s.processUser(ctx, heartbeat, user, &counters)
			if err != nil {
				if errors.Is(err, errStopPass) {
					stopped = true
					break
				}
				if ctx.Err() != nil {
					stopped = true
					break
				}
				counters.Failed++
				s.log(ctx, "error", "Failed to process free credit reset account", map[string]any{
					"userId": userIDString(user.ID),
					"error":  err.Error(),
					"stack":  string(debug.Stack()),
				})
			}
		}
		if stopped || ctx.Err() != nil || heartbeat.lost() {
			break
		}
		lastID = users[len(users)-1].ID
		if int64(len(users)) < s.cfg.BatchSize {
			break
		}
	}
	s.log(ctx, "info", "Free credit reset scan completed", map[string]any{
		"examined":    counters.Examined,
		"initialized": counters.Initialized,
		"granted":     counters.Granted,
		"zero":        counters.Zero,
		"skipped":     counters.Skipped,
		"failed":      counters.Failed,
	})
	return counters, nil
}

func (s *Service) processUser(ctx context.Context, heartbeat *leaseGuard, user User, counters *Counters) error {
	userID := userIDString(user.ID)
	twitch, ok := findTwitchAccount(user.Accounts)
	if !ok {
		counters.Skipped++
		return nil
	}
	if user.CreatedAt.IsZero() {
		return errors.New("Invalid time value")
	}
	now := s.now()
	period, ok := billing.ResolveFreeCreditPeriod(user.CreatedAt, now)
	if !ok {
		counters.Skipped++
		return nil
	}
	decision := billing.DecideFreeCreditReset(billing.FreeResetDecisionInput{
		UserID:              userID,
		PeriodSource:        "free_monthly",
		PeriodStartsAt:      period.Start,
		Previous:            user.FreeCreditReset,
		MaximumResetCredits: billing.AICreditsFreeLimit,
	})

	switch decision.Action {
	case billing.FreeResetInitialize:
		modified, err := s.deps.Users.InitializeBaseline(ctx, user, period, decision.ExternalID, now)
		if err != nil {
			return err
		}
		if modified {
			counters.Initialized++
		} else {
			counters.Skipped++
		}
		return nil
	case billing.FreeResetSkip:
		counters.Skipped++
		return nil
	}

	if user.FreeCreditReset == nil || user.FreeCreditReset.Status != "pending" {
		// Polar updates meters asynchronously after event ingestion.
		// Leave a just-closed period for the next scan.
		if now.Sub(period.Start) < meterSettle {
			counters.Skipped++
			return nil
		}
		// Resolve from the original anchor even after a missed run or a short
		// calendar month (e.g. Jan 31 -> Feb 28).
		prior, ok := billing.ResolveFreeCreditPeriod(user.CreatedAt, period.Start.Add(-time.Millisecond))
		if !ok || !prior.End.Equal(period.Start) {
			return errors.New("Cannot resolve previous Free credit period")
		}
		usedCredits, err := s.deps.Usage.ReadFreeResetUsage(ctx, billing.FreeResetUsageInput{
			CustomerID: user.PolarCustomerID,
			UserID:     userID,
			Start:      prior.Start,
			End:        period.Start,
		}, now)
		if err != nil {
			return err
		}
		if ctx.Err() != nil || heartbeat.lost() {
			return errStopPass
		}
		decision = billing.DecideFreeCreditReset(billing.FreeResetDecisionInput{
			UserID:              userID,
			PeriodSource:        "free_monthly",
			PeriodStartsAt:      period.Start,
			Previous:            user.FreeCreditReset,
			UsedCredits:         usedCredits,
			MaximumResetCredits: billing.AICreditsFreeLimit,
		})
		if decision.Action != billing.FreeResetGrant && decision.Action != billing.FreeResetCompleteZero {
			counters.Skipped++
			return nil
		}
		claimedCredits := int64(0)
		if decision.Action == billing.FreeResetGrant {
			claimedCredits = decision.Credits
		}
		claimed, err := s.deps.Users.ClaimReset(ctx, user, period, claimedCredits, decision.ExternalID, now)
		if err != nil {
			return err
		}
		if !claimed {
			counters.Skipped++
			return nil
		}
	}

	if decision.Action == billing.FreeResetCompleteZero {
		if err := s.deps.Users.CompleteZero(ctx, user, decision.ExternalID, now); err != nil {
			return err
		}
		counters.Zero++
		return nil
	}
	if decision.Action != billing.FreeResetGrant {
		counters.Skipped++
		return nil
	}

	eligible, err := s.deps.Users.ExistsPendingGrant(ctx, user, decision.ExternalID)
	if err != nil {
		return err
	}
	if !eligible {
		counters.Skipped++
		return nil
	}
	result := s.deps.Credits.GrantCredits(ctx, GrantRequest{
		CustomerID: user.PolarCustomerID,
		ChannelID:  twitch.ID,
		Credits:    decision.Credits,
		Reason:     "free_monthly_credit_reset",
		ExternalID: decision.ExternalID,
		Source:     "free_credit_reset_worker",
		AdminLogin: "free-credit-reset-worker",
	})
	if result.Error {
		if ctx.Err() != nil || heartbeat.lost() {
			return errStopPass
		}
		counters.Failed++
		message := result.Message
		if message == "" {
			message = "unknown Polar error"
		}
		s.log(ctx, "error", "Polar credit reset failed; pending grant will retry", map[string]any{
			"userId":    userID,
			"channelID": twitch.ID,
			"error":     message,
		})
		return nil
	}
	completedAt := s.now()
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseBound)
	defer cancel()
	completed, err := s.deps.Users.CompleteGrant(finishCtx, user, decision.ExternalID, completedAt)
	if err != nil {
		return err
	}
	if completed {
		if err := s.deps.Cache.ClearCreditsCache(finishCtx, twitch.ID); err != nil {
			return err
		}
		counters.Granted++
		return nil
	}
	counters.Failed++
	s.log(ctx, "error", "Polar accepted reset but ledger completion failed; stable event ID will protect retry", map[string]any{
		"userId":     userID,
		"channelID":  twitch.ID,
		"externalId": decision.ExternalID,
	})
	return nil
}

func (s *Service) now() time.Time {
	return s.deps.Clock.Now().UTC().Truncate(time.Millisecond)
}

func (s *Service) log(ctx context.Context, level, message string, fields map[string]any) {
	if s.deps.Logger != nil {
		s.deps.Logger.Log(ctx, level, message, fields)
	}
}

func findTwitchAccount(accounts []Account) (Account, bool) {
	for _, account := range accounts {
		if account.Type == "twitch" && account.ID != "" {
			return account, true
		}
	}
	return Account{}, false
}

func userIDString(id any) string {
	switch value := id.(type) {
	case bson.ObjectID:
		return value.Hex()
	case string:
		return value
	default:
		return fmt.Sprint(value)
	}
}

type leaseGuard struct {
	clock    Clock
	lease    Lease
	key      string
	owner    string
	ttl      time.Duration
	interval time.Duration

	stopCh   chan struct{}
	done     chan struct{}
	once     sync.Once
	lostFlag atomic.Bool
}

func newLeaseGuard(clock Clock, lease Lease, key, owner string, ttl, interval time.Duration) *leaseGuard {
	return &leaseGuard{
		clock:    clock,
		lease:    lease,
		key:      key,
		owner:    owner,
		ttl:      ttl,
		interval: interval,
		stopCh:   make(chan struct{}),
		done:     make(chan struct{}),
	}
}

func (g *leaseGuard) start() {
	go func() {
		defer close(g.done)
		for {
			select {
			case <-g.stopCh:
				return
			case <-g.clock.After(g.interval):
				renewCtx, cancel := context.WithTimeout(context.Background(), renewBound)
				extended, err := g.lease.Renew(renewCtx, g.key, g.owner, g.ttl)
				cancel()
				if err != nil || !extended {
					g.lostFlag.Store(true)
				}
			}
		}
	}()
}

func (g *leaseGuard) stop() {
	g.once.Do(func() { close(g.stopCh) })
	<-g.done
}

func (g *leaseGuard) lost() bool {
	return g.lostFlag.Load()
}

// parseFreeResetRecord converts a raw free_credit_reset subdocument into the
// decision record shape. Missing fields stay nil/empty like TS optional reads.
func parseFreeResetRecord(raw any) *billing.FreeResetRecord {
	value := doc.Map(raw)
	if value == nil {
		return nil
	}
	return &billing.FreeResetRecord{
		PeriodStart: doc.Get(value, "periodStart"),
		PeriodEnd:   doc.Get(value, "periodEnd"),
		Status:      doc.String(value, "status"),
		Credits:     doc.Get(value, "credits"),
		ExternalID:  doc.String(value, "externalId"),
	}
}
