package memory

import (
	"context"
	"errors"
	"fmt"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/email"
	"dimacron/internal/qdrant"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	Offline = "stream_offline"
	Weekly  = "weekly_maintenance"
	Monthly = "monthly_maintenance"
)

type Input struct {
	ChannelID, SessionID, StreamID, Source, Reason string
	Active                                         func(context.Context) error
}

type Result struct {
	Status, Message   string
	Failed, Uncertain bool
	Actions           map[string]int64
}

var errInactive = errors.New("stream memory claim lost")

func (in Input) check(ctx context.Context) error {
	if ctx.Err() != nil || in.Active == nil || in.Active(ctx) != nil {
		return errInactive
	}
	return nil
}

type Client struct {
	env       *core.Env
	repo      repository
	vectors   vectorStore
	account   func(context.Context, string) (*twitch.Account, error)
	ingest    func(context.Context, billing.Usage) (billing.Result, error)
	send      func(context.Context, email.Message) (email.SendResult, error)
	dashboard string
}

func New(env *core.Env, db *mongo.Database) *Client {
	mail := email.New(env)
	return &Client{env: env, repo: mongoStore{db}, vectors: qdrant.New(env), account: twitch.New(env).Account, ingest: billing.New(env).Ingest, send: mail.Send, dashboard: mail.DashboardURL()}
}

func (c *Client) personality(ctx context.Context, id string) (bson.M, error) {
	return c.repo.one(ctx, personalities, bson.M{"channelID": id}, nil)
}

func shouldRun(p bson.M, source string) bool {
	cfg := doc.Map(p, "learningConfig")
	switch source {
	case Offline:
		return enabled(p, "streamSummariesEnabled") && enabled(cfg, "postStreamSummaryEnabled")
	case Weekly:
		return enabled(cfg, "enabled") && enabled(cfg, "weeklyMaintenanceEnabled")
	default:
		return enabled(cfg, "enabled") && enabled(cfg, "monthlyMaintenanceEnabled")
	}
}

func scheduledMaintenance(in Input) bool {
	return ((in.Source == Weekly && in.Reason == "weekly_scheduled") ||
		(in.Source == Monthly && in.Reason == "monthly_scheduled")) &&
		doc.TrimSpace(in.SessionID) == "" &&
		doc.TrimSpace(in.StreamID) == ""
}

// Run returns retryable results only before any provider or storage effect.
// Callers must never retry an error, which may follow an accepted effect.
func (c *Client) Run(ctx context.Context, in Input) (Result, error) {
	if err := in.check(ctx); err != nil {
		return Result{}, err
	}
	p, err := c.personality(ctx, in.ChannelID)
	if err != nil {
		return Result{}, err
	}
	if !shouldRun(p, in.Source) {
		return Result{Status: "skipped"}, nil
	}
	account, err := c.account(ctx, in.ChannelID)
	if err != nil {
		return Result{}, err
	}
	s := &stream{channelID: in.ChannelID, channelName: "Unknown", language: doc.String(p, "language")}
	if account != nil {
		s.channelName = first(doc.TrimSpace(account.Name), "Unknown")
		s.tier, s.customerID = account.PlanTier, account.PolarCustomerID
	}
	if err := c.build(ctx, in, s); err != nil {
		if checkErr := in.check(ctx); checkErr != nil {
			return Result{}, checkErr
		}
		if errors.Is(err, errAbsentClosedSession) && scheduledMaintenance(in) {
			return Result{Status: "skipped", Message: errNoSession.Error()}, nil
		}
		msg := "Failed to build stream summary context"
		if errors.Is(err, errNoSession) {
			msg = errNoSession.Error()
		}
		return Result{Failed: true, Status: "failed", Message: msg}, nil
	}
	if err := in.check(ctx); err != nil {
		return Result{}, err
	}
	cfg := doc.Map(p, "learningConfig")
	duration := doc.Float(s.session, "duration_minutes")
	if in.Source == Offline && (duration < number(cfg, "summaryMinDurationMinutes", 20) || float64(s.chatCount) < number(cfg, "summaryMinChatMessages", 30)) {
		d := decision{
			headline:   "Stream summary for " + s.channelName,
			recap:      "Stream did not meet summary thresholds, so no memory actions were applied.",
			highlights: []string{"Duration: " + doc.FormatNumber(duration) + " minutes", fmt.Sprintf("Sampled chat messages: %d", s.chatCount)},
			actions:    []bson.M{},
		}
		a := applied{[]bson.M{}, bson.M{"proposed": 0, "applied": 0, "skipped": 0, "failed": 0}}
		return Result{Status: "noop"}, c.save(ctx, in, s, d, a, "noop")
	}
	d, err := c.decide(ctx, in, s, p)
	if err != nil {
		return Result{}, err
	}
	if err := in.check(ctx); err != nil {
		return Result{}, err
	}
	a, err := c.apply(ctx, in, s, d.actions, enabled(cfg, "enabled"))
	if err != nil {
		return Result{}, err
	}
	result := Result{Status: "noop", Actions: map[string]int64{}}
	for _, r := range a.results {
		result.Actions[doc.String(r, "action")+":"+doc.String(r, "status")]++
		if doc.String(r, "status") == "applied" {
			result.Status = "applied"
		}
	}
	if err := c.save(ctx, in, s, d, a, result.Status); err != nil {
		return result, err
	}
	if in.Source == Offline && d.failure == "" {
		if err := c.notify(ctx, in, s, d, a); err != nil {
			return result, err
		}
	}
	return result, nil
}

func (c *Client) save(ctx context.Context, in Input, s *stream, d decision, a applied, status string) error {
	row := s.session
	fields := bson.M{
		"channelID": in.ChannelID, "channel": s.channelName, "stream_session_id": row["_id"], "stream_id": doc.String(row, "stream_id"),
		"started_at": doc.Time(row, "started_at"), "ended_at": doc.Time(row, "ended_at"),
		"headline": d.headline, "recap": d.recap, "highlights": d.highlights, "chat_messages_sampled": s.chatCount, "snapshot_count": len(s.snapshots),
		"proposed_actions": d.actions, "applied_actions": a.results, "totals": a.totals, "status": status, "source": in.Source, "error_message": d.failure,
	}
	for _, k := range []string{"duration_minutes", "average_viewers", "peak_viewers", "follows", "subs", "bits", "donations"} {
		fields[k] = doc.NumberValue(doc.Float(row, k))
	}
	if err := in.check(ctx); err != nil {
		return err
	}
	return c.repo.save(ctx, bson.M{"channelID": in.ChannelID, "stream_session_id": row["_id"], "source": in.Source}, fields, doc.JSTime(c.env.Clock.Now()))
}
