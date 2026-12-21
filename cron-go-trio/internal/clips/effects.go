package clips

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/doc"
	"dimacron/internal/email"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type billingClient interface {
	GetCredits(context.Context, billing.User, string, bool) (billing.Credits, error)
	Ingest(context.Context, billing.Usage) (billing.Result, error)
}

func (f *flow) delay(phase string) time.Duration {
	ms := doc.StringToNumber(f.env.Vars.Get("CLIP_RECOMMENDATION_" + phase + "_RETRY_DELAY_MS"))
	if !doc.IsFinite(ms) || ms == 0 {
		if phase == "BILLING" {
			return 6 * time.Hour
		}
		return time.Hour
	}
	return max(time.Minute, time.Duration(ms)*time.Millisecond)
}

func (f *flow) checkCredits(ctx context.Context) error {
	user := billing.User{
		CustomerID: doc.String(f.user, "polar_sh_customer_id"), ExternalID: shared.ObjectIDString(f.user["_id"]),
		PlanTier: doc.String(f.user, "plan_tier"), PlanUntil: doc.Time(f.user, "plan_tier_until"),
		PlanEventAt: doc.Time(f.user, "polar_plan_event_at"), PlanEventKey: doc.String(f.user, "polar_plan_event_key"),
	}
	readCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	credits, err := f.billing.GetCredits(readCtx, user, f.channel, false)
	if err != nil {
		return errors.New("Unable to check AI credits")
	}
	required := f.chargeCredits()
	if credits.Balance < required {
		return fmt.Errorf("Not enough AI credits. Required %s, available %s.", doc.FormatNumber(required), doc.FormatNumber(credits.Balance))
	}
	if user.CustomerID == "" {
		return errors.New("A billing customer is required to charge clip recommendation credits.")
	}
	return nil
}

// chargeCredits is what the analysis will charge: the list price, or the logo
// banner price when it was queued with the banner live.
func (f *flow) chargeCredits() float64 {
	list := doc.Float(f.rec, "costCredits")
	if f.brandBannerEligible() {
		return billing.DiscountedCredits(list)
	}
	return list
}

func (f *flow) brandBannerEligible() bool { return doc.Bool(f.rec, "brandBannerEligible") }

func (f *flow) charge(ctx context.Context, verify bool) error {
	attempted := f.now()
	count := max(0, doc.Float(f.rec, "billingAttemptCount")) + 1
	set := bson.M{"billingAttemptCount": doc.NumberValue(count), "billingLastAttemptAt": attempted}
	var err error
	if verify {
		err = f.checkCredits(ctx)
	}
	if err == nil {
		if err = f.active(ctx); err != nil {
			return err
		}
		id := "clip-recommendation-charge:" + cmp.Or(doc.String(f.rec, "queueJobID"), f.id())
		// Fixed-price mode expects cents. Polar must accept this exact external
		// ID before the shared client projects either a debit or a receipt.
		chargeCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		_, err = f.billing.Ingest(chargeCtx, billing.Usage{
			CustomerID: doc.String(f.user, "polar_sh_customer_id"), ChannelID: f.channel, ExternalID: id,
			Cost: doc.Float(f.rec, "costCredits") / 1000, Reason: "vod_clip_recommendation", Mode: "immediate",
			Discount: billing.ApplyDiscount(f.brandBannerEligible()),
			Usage:    map[string]any{"requestId": id, "category": "clip_recommendation", "operation": "analyze_vod", "source": "clip_recommendation", "provider": "openrouter", "resourceType": "vod_analysis", "resourceId": id},
		})
		if err != nil {
			err = errors.New("Failed to charge AI credits")
		}
	}
	if err != nil {
		set["billingStatus"], set["chargeError"], set["billingNextRetryAt"] = "failed", err.Error(), attempted.Add(f.delay("BILLING"))
		if saveErr := f.save(ctx, set); saveErr != nil {
			return saveErr
		}
		return errBilling
	}
	set["billingStatus"], set["chargeError"], set["chargedAt"], set["billingNextRetryAt"] = "charged", "", f.now(), nil
	if err = f.save(ctx, set); err != nil {
		return err
	}
	if err = f.store.analyzed(ctx, f.channel, f.now()); err != nil {
		f.env.Log.Warn("Failed to update clip recommendation completion timestamp", nil)
	}
	return nil
}

var errBilling = errors.New("clip billing retry scheduled")

// encodeURIComponent leaves these punctuation marks unescaped.
func component(s string) string {
	return strings.NewReplacer("+", "%20", "%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*").Replace(url.QueryEscape(s))
}

func (f *flow) message() (email.Message, error) {
	if raw := f.rec["notificationPayload"]; raw != nil {
		if payload, ok := raw.(email.Message); ok {
			return payload, nil
		}
		var payload email.Message
		b, err := bson.Marshal(raw)
		if err != nil {
			return payload, err
		}
		if err = bson.Unmarshal(b, &payload); err != nil {
			return payload, err
		}
		if len(payload.To) == 0 || payload.From == "" || payload.HTML == "" || payload.Subject == "" || payload.Text == "" {
			return payload, errors.New("Invalid saved clip notification")
		}
		return payload, nil
	}
	var account any
	for _, a := range doc.Array(f.user, "accounts") {
		if doc.String(a, "type") == "twitch" && doc.String(a, "id") == f.channel {
			account = a
			break
		}
	}
	to := cmp.Or(doc.String(account, "email"), doc.String(f.user, "email"))
	if to == "" {
		return email.Message{}, nil
	}
	name := doc.Trimmed(f.job.Data, "channel")
	return email.RenderVodClipAnalysisFinished(f.mail.From(), to, email.VodClipAnalysisFinishedParams{
		StreamerName:  cmp.Or(name, doc.String(account, "name"), doc.String(f.user, "name"), "streamer"),
		ApprovedCount: int(doc.Int(f.rec, "approvedCount")), Language: doc.String(f.user, "language"),
		DashboardURL: f.mail.DashboardURL() + "/" + component(cmp.Or(name, f.channel)) + "/modules/clip-recommendations",
	}), nil
}

func (f *flow) notify(ctx context.Context) error {
	if f.rec["notificationStatus"] == "sent" {
		return nil
	}
	attempted := f.now()
	payload, err := f.message()
	if err != nil {
		return err
	}
	if len(payload.To) == 0 {
		return f.save(ctx, bson.M{"notificationStatus": "not_required", "notificationLastAttemptAt": attempted, "notificationError": "", "notificationNextRetryAt": nil, "notifiedAt": nil})
	}
	// A restart after a successful send must reuse the exact rendered content.
	set := bson.M{"notificationLastAttemptAt": attempted, "notificationStatus": "pending"}
	if f.rec["notificationPayload"] == nil {
		set["notificationPayload"] = payload
	}
	if err = f.save(ctx, set); err != nil {
		return err
	}
	if err = f.active(ctx); err != nil {
		return err
	}
	id := "clip-recommendation-complete:" + cmp.Or(doc.String(f.rec, "queueJobID"), f.id())
	if _, err = f.mail.SendRendered(ctx, payload, id); err != nil {
		// Provider rejections are reconciled on the notification schedule. The
		// transport job can be acknowledged once this deadline is durable.
		return f.save(ctx, bson.M{"notificationStatus": "failed", "notificationError": doc.LimitRunes(err.Error(), 2000), "notificationNextRetryAt": attempted.Add(f.delay("NOTIFICATION"))})
	}
	return f.save(ctx, bson.M{"notificationStatus": "sent", "notificationError": "", "notificationNextRetryAt": nil, "notifiedAt": f.now()})
}
