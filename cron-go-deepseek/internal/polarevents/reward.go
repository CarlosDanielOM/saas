package polarevents

import (
	"context"
	"errors"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/wire"
)

var errRewardDuplicate = errors.New("reward reservation duplicate")

type rewardPayer struct {
	ID               any
	ReferrerID       any
	HasReferrer      bool
	ReferralCodeUsed any
}

type rewardStore interface {
	EnsureRewardIndexes(ctx context.Context) error
	FindRewardReservation(ctx context.Context, idempotencyKey string) (map[string]any, bool, error)
	FindLegacyReward(ctx context.Context, orderID, idempotencyKey string) (bool, error)
	FindRewardPayer(ctx context.Context, ownerUserID string) (*rewardPayer, bool, error)
	HasActiveReferralCode(ctx context.Context, code string, referrerID any) (bool, error)
	UserExists(ctx context.Context, userID any) (bool, error)
	FindBotBeneficiary(ctx context.Context) (any, bool, error)
	ReserveReward(ctx context.Context, idempotencyKey string, fields bson.M) (map[string]any, error)
	CreditRewardBeneficiary(ctx context.Context, beneficiaryID, reservationID, amount any) (map[string]any, bool, error)
	UserAppliedReward(ctx context.Context, beneficiaryID, reservationID any) (bool, error)
	CompleteReward(ctx context.Context, reservationID any, appliedAt time.Time, balanceAfter any, hasBalance bool) error
}

func rewardPlanType(productID string) string {
	switch productID {
	case domain.PolarProductProID:
		return "PRO"
	case domain.PolarProductPremiumID:
		return "PREMIUM"
	case domain.PolarProductFreeID:
		return "FREE"
	default:
		return "FREE"
	}
}

func subscriptionRewardAmount(planType, cadence string) int64 {
	switch planType {
	case "PREMIUM":
		if cadence == "monthly" {
			return 50
		}
		if cadence == "yearly" {
			return 500
		}
	case "PRO":
		if cadence == "monthly" {
			return 100
		}
		if cadence == "yearly" {
			return 1000
		}
	}
	return 0
}

func rewardReservationApplied(reservation map[string]any) bool {
	value, exists := lookupPresent(reservation, "appliedAt")
	if !exists || value == nil {
		return false
	}
	return jsTruthy(value)
}

// ApplyPaidOrderReward ports applyPaidOrderReward: one permanent reservation
// per paid order, one atomic beneficiary credit guarded by the applied receipt
// ID, and one durable completion receipt. Replays after any response loss
// resume the frozen reservation instead of re-evaluating settings or paying
// again.
func (c *Client) ApplyPaidOrderReward(ctx context.Context, input domain.PolarRewardInput) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if wire.TrimSpace(input.OrderID) == "" {
		return errors.New("Paid order reward requires an order ID")
	}
	store := c.rewards()
	if err := store.EnsureRewardIndexes(ctx); err != nil {
		return err
	}
	idempotencyKey := "polar:paid-order:" + input.OrderID
	reservation, found, err := store.FindRewardReservation(ctx, idempotencyKey)
	if err != nil {
		return err
	}
	if !found || reservation == nil {
		planType := rewardPlanType(input.ProductID)
		amount := subscriptionRewardAmount(planType, input.Cadence)
		if amount <= 0 {
			return nil
		}
		legacy, legacyErr := store.FindLegacyReward(ctx, input.OrderID, idempotencyKey)
		if legacyErr != nil {
			return legacyErr
		}
		if legacy {
			return nil
		}
		if !isObjectIDHex(input.OwnerUserID) {
			return errors.New("Paid order reward requires a canonical owner user ID")
		}
		payer, payerFound, payerErr := store.FindRewardPayer(ctx, input.OwnerUserID)
		if payerErr != nil {
			return payerErr
		}
		if !payerFound || payer == nil {
			return errors.New("Paid order reward owner not found")
		}
		var beneficiary any
		rewardTargetType := "bot"
		referralCodeUsed, codeOK := payer.ReferralCodeUsed.(string)
		if payer.HasReferrer && jsTruthy(payer.ReferrerID) && codeOK && referralCodeUsed != "" {
			active, activeErr := store.HasActiveReferralCode(ctx, strings.ToLower(referralCodeUsed), payer.ReferrerID)
			if activeErr != nil {
				return activeErr
			}
			if active {
				exists, existsErr := store.UserExists(ctx, payer.ReferrerID)
				if existsErr != nil {
					return existsErr
				}
				if exists {
					beneficiary = payer.ReferrerID
					rewardTargetType = "referrer"
				}
			}
		}
		if beneficiary == nil {
			botID, botFound, botErr := store.FindBotBeneficiary(ctx)
			if botErr != nil {
				return botErr
			}
			if !botFound || botID == nil {
				return errors.New("Paid order reward beneficiary not found")
			}
			beneficiary = botID
		}
		metadata := bson.M{
			"referralCodeUsed":  payer.ReferralCodeUsed,
			"referredUserId":    payer.ID,
			"subscriptionId":    input.OrderID,
			"planId":            input.ProductID,
			"description":       "Subscription reward for " + planType + " (" + input.Cadence + ")",
			"externalReference": idempotencyKey,
			"rewardTargetType":  rewardTargetType,
		}
		now := c.Now()
		fields := bson.M{
			"idempotencyKey": idempotencyKey,
			"user":           beneficiary,
			"type":           "subscription_reward",
			"amount":         amount,
			"balanceAfter":   nil,
			"metadata":       metadata,
			"createdAt":      now,
			"updatedAt":      now,
		}
		reservation, err = store.ReserveReward(ctx, idempotencyKey, fields)
		if err != nil {
			if !errors.Is(err, errRewardDuplicate) {
				return err
			}
			reservation, found, err = store.FindRewardReservation(ctx, idempotencyKey)
			if err != nil {
				return err
			}
			if !found || reservation == nil {
				return errors.New("Paid order reward reservation not found")
			}
		}
		if reservation == nil {
			return errors.New("Paid order reward reservation not found")
		}
	}
	if rewardReservationApplied(reservation) {
		return nil
	}
	reservationID := doc.Get(reservation, "_id")
	beneficiaryID := doc.Get(reservation, "user")
	amount := doc.Get(reservation, "amount")
	credited, creditedFound, creditErr := store.CreditRewardBeneficiary(ctx, beneficiaryID, reservationID, amount)
	if creditErr != nil {
		return creditErr
	}
	if !creditedFound {
		applied, appliedErr := store.UserAppliedReward(ctx, beneficiaryID, reservationID)
		if appliedErr != nil {
			return appliedErr
		}
		if !applied {
			return errors.New("Paid order reward reserved beneficiary not found")
		}
	}
	var balanceAfter any
	hasBalance := false
	if creditedFound && credited != nil {
		if value, exists := lookupPresent(credited, "token_balance"); exists {
			balanceAfter = value
			hasBalance = true
		}
	}
	return store.CompleteReward(ctx, reservationID, c.Now(), balanceAfter, hasBalance)
}
