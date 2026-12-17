package goals

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// GoalActionExecutor delivers goal completion/failure actions. The job package
// wires it to the shared AST engine (message actions use ModeDeliverLiteral,
// AST actions use ModeExecute); internal/goals never imports internal/ast.
type GoalActionExecutor interface {
	ExecuteMessageAction(ctx context.Context, channelID, text string) error
	ExecuteASTAction(ctx context.Context, channelID, goalID, source string, plan GoalPlan) error
}

// SessionRefreshPublisher asks the API's widget feed to refresh a channel's
// custom widget session (fire-and-forget session.refresh message).
type SessionRefreshPublisher interface {
	PublishSessionRefresh(ctx context.Context, channelID string, timestampMs int64) error
}

// Client implements the goals feature over the platform clients. New(env)
// performs no I/O; production stores resolve the shared MongoDB lazily.
type Client struct {
	env            *platform.Env
	clock          platform.Clock
	logger         platform.Logger
	store          Store
	actionExecutor GoalActionExecutor
	publisher      SessionRefreshPublisher
}

// New returns a lazy goals client bound to env.
func New(env *platform.Env) *Client {
	client := &Client{env: env}
	if env != nil {
		client.clock = env.Clock
		client.logger = env.Log
	}
	return client
}

// SetActionExecutor wires goal action delivery (used by the goals worker).
func (c *Client) SetActionExecutor(executor GoalActionExecutor) {
	if c != nil {
		c.actionExecutor = executor
	}
}

func (c *Client) nowMs() int64 {
	clock := platform.Clock(nil)
	if c != nil {
		clock = c.clock
		if clock == nil && c.env != nil {
			clock = c.env.Clock
		}
	}
	if clock == nil {
		clock = platform.RealClock{}
	}
	return clock.Now().UnixMilli()
}

func (c *Client) logError(ctx context.Context, worker, message string, fields map[string]any) {
	if c == nil || c.logger == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = c.logger.Log(ctx, platform.LogLevelError, worker, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}

func (c *Client) resolveStore(ctx context.Context, caller string) (Store, error) {
	if c != nil && c.store != nil {
		return c.store, nil
	}
	if c == nil || c.env == nil || c.env.Mongo == nil {
		return nil, errors.New("goals: Mongo client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := c.env.Mongo.Database(ctx, caller)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("goals: Mongo database is nil")
	}
	return newMongoStore(db), nil
}

// EncodeWidgetSessionRefresh builds the baseline widget-feed pub/sub payload:
// {"channel":channel,"type":"session.refresh","data":{},"timestamp":ms}.
func EncodeWidgetSessionRefresh(channelID string, timestampMs int64) []byte {
	message := struct {
		Channel   string         `json:"channel"`
		Type      string         `json:"type"`
		Data      map[string]any `json:"data"`
		Timestamp int64          `json:"timestamp"`
	}{
		Channel:   channelID,
		Type:      "session.refresh",
		Data:      map[string]any{},
		Timestamp: timestampMs,
	}
	return []byte(jsStringify(message))
}

func (c *Client) requestWidgetSessionRefresh(ctx context.Context, channelID string) {
	if c == nil {
		return
	}
	timestamp := c.nowMs()
	if c.publisher != nil {
		_ = c.publisher.PublishSessionRefresh(ctx, channelID, timestamp)
		return
	}
	if c.env == nil || c.env.Cache == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	publishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	client, err := c.env.Cache.Client(publishCtx, "PubSubManager")
	if err != nil || client == nil {
		return
	}
	payload := EncodeWidgetSessionRefresh(channelID, timestamp)
	_ = client.Publish(publishCtx, "widget-feed", payload).Err()
}

func isLegacyBitsEventType(eventType string) bool {
	return eventType == "channel.cheer" || eventType == "channel.bit.use"
}

// ApplyChannelGoalEvent ports goals/service.ts applyGoalEvent. It records
// contributions for active goals from one journaled Twitch event.
func (c *Client) ApplyChannelGoalEvent(
	ctx context.Context,
	source, channelID, eventKey, eventType, originalEventType string,
	occurredAt, journaledAt, expiresAt time.Time,
	eventPayload any,
) error {
	ctx = normalizeGoalContext(ctx)
	if source != "twitch-eventsub" || channelID == "" || expiresAt.UnixMilli() <= c.nowMs() {
		return nil
	}
	store, err := c.resolveStore(ctx, "goals-events")
	if err != nil {
		return err
	}
	raw, err := objectValue(eventPayload)
	if err != nil {
		return err
	}
	var metric GoalMetric
	var amount int64
	switch eventType {
	case "channel.follow.received":
		metric = GoalMetricFollows
		amount = 1
	case "channel.subscription.received":
		if jsTruthy(raw["is_gift"]) {
			return nil
		}
		metric = GoalMetricSubs
		amount = 1
	case "channel.subscription.gifted":
		metric = GoalMetricSubs
		amount, err = GoalInteger(raw["total"])
		if err != nil {
			return err
		}
	case "channel.bits.received":
		if isLegacyBitsEventType(originalEventType) {
			createdAt, found, err := store.FindCanonicalBitsCreatedAt(ctx, channelID)
			if err != nil {
				return err
			}
			if found {
				createdMs, ok := wire.ParseJSTimeMs(createdAt)
				if !ok || createdMs <= occurredAt.UnixMilli() {
					return nil
				}
			}
		}
		metric = GoalMetricBits
		amount, err = GoalInteger(raw["bits"])
		if err != nil {
			return err
		}
	default:
		return nil
	}
	state, err := store.FindGoalSet(ctx, channelID)
	if err != nil {
		return err
	}
	now := c.nowMs()
	changed := false
	if state != nil {
		for _, goal := range state.Goals {
			if goal.Metric != metric && !(goal.Metric == GoalMetricCurrency && (metric == GoalMetricBits || metric == GoalMetricSubs)) {
				continue
			}
			if journaledAt.UnixMilli() < goal.CreatedAt || !Eligible(goal, occurredAt.UnixMilli(), now) {
				continue
			}
			var contribution int64
			if goal.Metric == GoalMetricCurrency {
				if goal.Currency == nil {
					return errors.New("Goal currency is not configured")
				}
				base := goal.Currency.SubscriptionValue
				if metric == GoalMetricBits {
					base = goal.Currency.BitValue
				}
				contribution, err = GoalWeightedAmount(base, amount)
				if err != nil {
					return err
				}
			} else {
				contribution = amount
			}
			if contribution == 0 {
				continue
			}
			id := wire.SHA256Hex([]byte(goal.ID + ":" + eventKey))
			entry := Contribution{
				Channel:    channelID,
				Goal:       goal.ID,
				OccurredAt: occurredAt.UnixMilli(),
				Amount:     contribution,
			}
			if goal.Mode == GoalModeRolling && goal.WindowSeconds != nil {
				expires := time.UnixMilli(occurredAt.UnixMilli() + *goal.WindowSeconds*1000).UTC()
				entry.ExpiresAt = &expires
			}
			if err := c.insertContribution(ctx, store, id, entry); err != nil {
				return err
			}
			changed = true
		}
	}
	if changed {
		c.requestWidgetSessionRefresh(ctx, channelID)
	}
	return nil
}

// AssertCustomGoalReceiptCompatible is the read-only admission check before
// journaling an explicit custom goal contribution.
func (c *Client) AssertCustomGoalReceiptCompatible(ctx context.Context, channelID, eventKey, itemKey string, quantity int64) error {
	ctx = normalizeGoalContext(ctx)
	if channelID == "" || eventKey == "" {
		return goalError("invalid", "Custom goal receipt identity is required")
	}
	if _, err := GoalItemKey(itemKey); err != nil {
		return err
	}
	if _, err := GoalInteger(quantity); err != nil {
		return err
	}
	store, err := c.resolveStore(ctx, "goals-custom-admission")
	if err != nil {
		return err
	}
	previous, err := store.FindCustomReceipt(ctx, customReceiptID(channelID, eventKey))
	if err != nil {
		return err
	}
	if previous != nil && previous.Fingerprint != customFingerprint(itemKey, quantity) {
		return customGoalReceiptConflict()
	}
	return nil
}

// ApplyCustomGoalEvent ports goals/service.ts applyCustomGoalEvent.
func (c *Client) ApplyCustomGoalEvent(
	ctx context.Context,
	source, eventType, topic, channelID, eventKey string,
	occurredAt, journaledAt, expiresAt time.Time,
	payload bson.M,
) error {
	ctx = normalizeGoalContext(ctx)
	if source != "goals-custom" || eventType != "goal.item.added" || topic != "domain" || channelID == "" || expiresAt.UnixMilli() <= c.nowMs() {
		return nil
	}
	if eventKey == "" || occurredAt.IsZero() || journaledAt.IsZero() {
		return goalError("invalid", "Invalid custom goal receipt identity or time")
	}
	itemKey, err := GoalItemKey(payload["itemKey"])
	if err != nil {
		return err
	}
	quantity, err := GoalInteger(payload["quantity"])
	if err != nil {
		return err
	}
	store, err := c.resolveStore(ctx, "goals-custom-events")
	if err != nil {
		return err
	}
	receiptID := customReceiptID(channelID, eventKey)
	fingerprint := customFingerprint(itemKey, quantity)
	receipt := CustomReceipt{
		Channel:         channelID,
		Fingerprint:     fingerprint,
		ItemKey:         itemKey,
		Quantity:        quantity,
		OccurredAt:      float64(occurredAt.UnixMilli()),
		JournaledAt:     float64(journaledAt.UnixMilli()),
		TimestampsValid: true,
	}
	var storedReceipt *CustomReceipt
	var receiptErr error
	storedReceipt, receiptErr = store.UpsertCustomReceipt(ctx, receiptID, fingerprint, receipt)
	if receiptErr != nil {
		if errors.Is(receiptErr, ErrDuplicateKey) {
			existing, findErr := store.FindCustomReceipt(ctx, receiptID)
			if findErr != nil {
				return findErr
			}
			if existing == nil || existing.Fingerprint != fingerprint {
				return customGoalReceiptConflict()
			}
			storedReceipt = existing
		} else {
			return receiptErr
		}
	}
	if storedReceipt == nil || !storedReceipt.TimestampsValid {
		return errCustomReceiptInvalidTimestamps
	}
	state, err := store.FindGoalSet(ctx, channelID)
	if err != nil {
		return err
	}
	now := c.nowMs()
	changed := false
	if state != nil {
		for _, goal := range state.Goals {
			if goal.Metric != GoalMetricCurrency || goal.Currency == nil ||
				storedReceipt.JournaledAt < float64(goal.CreatedAt) ||
				!Eligible(goal, int64(storedReceipt.OccurredAt), now) {
				continue
			}
			amount, err := CustomGoalDelta(goal.Currency, itemKey, quantity)
			if err != nil {
				return err
			}
			if amount == nil || *amount == 0 {
				continue
			}
			occurred := int64(storedReceipt.OccurredAt)
			id := wire.SHA256Hex([]byte(goal.ID + ":" + eventKey))
			entry := Contribution{
				Channel:    channelID,
				Goal:       goal.ID,
				OccurredAt: occurred,
				Amount:     *amount,
			}
			if goal.Mode == GoalModeRolling && goal.WindowSeconds != nil {
				expires := time.UnixMilli(occurred + *goal.WindowSeconds*1000).UTC()
				entry.ExpiresAt = &expires
			}
			if err := c.insertContribution(ctx, store, id, entry); err != nil {
				return err
			}
			changed = true
		}
	}
	if changed {
		c.requestWidgetSessionRefresh(ctx, channelID)
	}
	return nil
}

func (c *Client) insertContribution(ctx context.Context, store Store, id string, contribution Contribution) error {
	err := store.UpsertContribution(ctx, id, contribution)
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrDuplicateKey) {
		return err
	}
	existing, findErr := store.FindContribution(ctx, id)
	if findErr != nil {
		return findErr
	}
	if existing == nil || existing.Channel != contribution.Channel || existing.Goal != contribution.Goal ||
		existing.OccurredAt != contribution.OccurredAt || existing.Amount != contribution.Amount {
		return err
	}
	return nil
}
