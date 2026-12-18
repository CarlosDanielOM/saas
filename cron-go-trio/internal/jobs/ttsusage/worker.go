package ttsusage

import (
	"context"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/tts"
)

const batchSize = 25

type store interface {
	claim(context.Context, time.Time) (*tts.Pending, error)
	retry(context.Context, *tts.Pending, time.Time, string, bool) error
	remove(context.Context, *tts.Pending) error
}

type sender interface {
	Ingest(context.Context, billing.Usage) (billing.Result, error)
	Flush(context.Context, string) error
}

type worker struct {
	env      *core.Env
	rows     store
	polar    sender
	stopping context.Context
}

func (w worker) pass(ctx context.Context) (core.Outcome, error) {
	var out core.Outcome
	sent, fromProvider := 0, 0
	for out.Events < batchSize && w.stopping.Err() == nil {
		now := w.env.Clock.Now()
		row, err := w.rows.claim(ctx, now)
		if err != nil {
			return out, err
		}
		if row == nil {
			break
		}
		out.Events++
		finish := core.BeginWorkerItem(w.env, row.OccurredAt)
		if row.Queued {
			// The queue already owns the event, including its provider charge.
			if err = w.polar.Flush(ctx, row.ChannelID); err != nil {
				out.Failed = true
				err = w.rows.retry(ctx, row, now.Add(time.Minute), "Polar flush failed", true)
				finish(core.ErrPassFailed)
				if err != nil {
					return out, err
				}
				core.WorkerRetry(w.env)
				continue
			}
		} else {
			cost, lookupErr := tts.LookupGeneration(ctx, w.env, row.GenerationID)
			var usd float64
			switch {
			case cost != nil:
				usd = *cost
				fromProvider++
			case now.Sub(row.OccurredAt) < 15*time.Minute:
				message := ""
				if lookupErr != nil {
					out.Failed = true
					message = lookupErr.Error()
				}
				err = w.rows.retry(ctx, row, now.Add(20*time.Second), message, false)
				if err != nil {
					finish(err)
					return out, err
				}
				finish(lookupErr)
				core.WorkerRetry(w.env)
				continue
			default:
				usd = tts.ListPriceCostUSD(row.Provider, row.Backend, row.Bytes)
				reason := "generation not found"
				if lookupErr != nil {
					reason = lookupErr.Error()
				}
				w.env.Log.Error("OpenRouter never reported this voice line, using the list price", core.Fields{
					"worker": "tts_usage", "channelID": row.ChannelID, "entryId": row.EntryID, "costUsd": usd, "reason": reason,
				})
			}
			result, deliveryErr := w.polar.Ingest(ctx, row.Event(usd))
			if deliveryErr != nil {
				out.Failed = true
				err = w.rows.retry(ctx, row, now.Add(time.Minute), "Polar ingest failed", result.Queued)
				finish(deliveryErr)
				if err != nil {
					return out, err
				}
				core.WorkerRetry(w.env)
				message := "Voice usage could not be sent to Polar, retrying"
				if result.Queued {
					message = "Polar unavailable, the voice usage waits in the durable queue"
				}
				w.env.Log.Error(message, core.Fields{"worker": "tts_usage", "channelID": row.ChannelID, "entryId": row.EntryID, "attempts": row.Attempts})
				continue
			}
		}
		err = w.rows.remove(ctx, row)
		finish(err)
		if err != nil {
			return out, err
		}
		sent++
	}
	if sent > 0 {
		w.env.Log.Info("Voice usage sent with provider cost", core.Fields{"worker": "tts_usage", "count": sent, "fromProvider": fromProvider})
	}
	out.Ready = out.Events == batchSize
	return out, nil
}

func delay(out *core.Outcome) time.Duration {
	if out != nil && out.Ready && !out.Failed {
		return 0
	}
	return 5 * time.Second
}

func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, core.Spec{
		Name: "tts-usage", Prefix: "tts_usage", BatchMetric: "batch_lines",
		DryRun:    "Voice usage: sends each OpenRouter voice line to Polar once OpenRouter reports what it charged",
		OnFailure: core.Retry, Watchdog: 10 * time.Minute,
		Setup: func(stop context.Context) (core.Runtime, error) {
			db, err := env.Mongo.Database(stop, "tts-usage")
			if err != nil {
				return core.Runtime{}, err
			}
			rows := pendingStore{db.Collection(tts.PendingCollection), env.Clock}
			w := worker{env, rows, billing.New(env), stop}
			return core.Runtime{Pass: w.pass, Delay: delay, Health: rows.health}, nil
		},
	})
}
