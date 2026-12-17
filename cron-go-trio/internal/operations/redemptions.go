package operations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func expiredAt(row bson.D, now time.Time) bool {
	parts := make(map[string]int, 3)
	for _, part := range []string{"year", "month", "day"} {
		raw := doc.Get(row, "expireDate", part)
		switch raw.(type) {
		case int, int32, int64, float32, float64:
		default:
			return false
		}
		if !doc.IsFinite(doc.Float(raw)) {
			return false
		}
		parts[part] = int(doc.Int(raw))
	}
	year := parts["year"]
	if year >= 0 && year <= 99 {
		year += 1900
	}
	// The stored month is zero based and expiry is strict local midnight.
	expires := time.Date(year, time.Month(parts["month"]+1), parts["day"], 0, 0, 0, 0, time.Local)
	return now.UnixMilli() > expires.UnixMilli()
}

func (s *service) vips(ctx context.Context, id, login string) error {
	rows, err := s.rows(ctx, "vips", bson.M{"channelID": id, "vip": true})
	if err != nil {
		return err
	}
	now := s.env.Clock.Now()
	for _, row := range rows {
		if !expiredAt(row, now) {
			continue
		}
		uid := doc.String(row, "userID")
		if uid == "" {
			return errors.New("Missing VIP user id")
		}
		if res := s.tw.RemoveChannelVIP(ctx, id, uid); res.Error {
			s.env.Log.Error("Error removing VIP", core.Fields{"where": "unVIPExpiredUser", "channel": login, "status": res.Status})
			return errors.New("Removing expired VIPs failed: Error removing VIP")
		}
		if _, err := s.db.Collection("vips").DeleteOne(ctx, bson.M{"userID": uid, "channelID": id}); err != nil {
			return err
		}
	}
	return nil
}

func (s *service) rewards(ctx context.Context, id string) error {
	account, err := s.tw.Account(ctx, id)
	// The TS account helper logs cache failures and returns null. A missing
	// account takes the same benign channel_not_premium path as the free tier.
	if err != nil || account == nil || account.PlanTier == "free" {
		return ctx.Err()
	}
	rows, err := s.rows(ctx, "redemptionrewards", bson.M{"channelID": id, "returnToOriginalCost": true})
	if err != nil || len(rows) == 0 {
		return err
	}
	token, err := s.tw.AccessToken(ctx, id, "")
	if err != nil || token == "" {
		return errors.New("Resetting redemption costs failed: Failed to authenticate")
	}
	for _, row := range rows {
		if err := patchReward(ctx, s.env.HTTP, id, token, row); err != nil {
			return err
		}
	}
	return nil
}

func patchReward(ctx context.Context, client core.HTTP, id string, token twitch.Secret, row bson.D) error {
	rid := doc.String(row, "rewardID")
	if rid == "" || rid == "." || rid == ".." {
		return errors.New("Invalid reward id")
	}
	payload, err := doc.Marshal(bson.D{{Key: "title", Value: doc.String(row, "title")}, {Key: "prompt", Value: doc.String(row, "prompt")}, {Key: "cost", Value: doc.Get(row, "originalCost")}})
	if err != nil {
		return err
	}
	target := "https://api.domdimabot.com/rewards/" + url.PathEscape(id) + "/" + url.PathEscape(rid)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, target, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token.Reveal())
	res, err := client.Do(req)
	if err != nil {
		return errors.New("Resetting redemption costs failed: Internal server error")
	}
	defer res.Body.Close()
	var reply map[string]any
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil || json.Unmarshal(raw, &reply) != nil || reply == nil || doc.Truthy(reply["error"]) {
		return errors.New("Resetting redemption costs failed: Error updating reward")
	}
	return nil
}
