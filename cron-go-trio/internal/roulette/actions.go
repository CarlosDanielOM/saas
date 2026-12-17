package roulette

import (
	"context"
	"errors"
	"sync"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type Actor struct {
	UserID          string  `bson:"userId"`
	UserLogin       string  `bson:"userLogin"`
	UserDisplayName string  `bson:"userDisplayName"`
	Argument        *string `bson:"argument,omitempty"`
}

func (a *Actor) ArgumentText() string {
	if a == nil || a.Argument == nil {
		return ""
	}
	return *a.Argument
}

type WinnerAction struct {
	DrawID     string   `bson:"drawId"`
	RouletteID string   `bson:"rouletteId"`
	ItemID     string   `bson:"itemId"`
	Label      string   `bson:"label"`
	Source     string   `bson:"source"`
	DueAt      float64  `bson:"dueAt"`
	Status     string   `bson:"status"`
	Actor      *Actor   `bson:"actor,omitempty"`
	StartedAt  *float64 `bson:"startedAt,omitempty"`
	FinishedAt *float64 `bson:"finishedAt,omitempty"`
}

func actionDue(actions []WinnerAction) *float64 {
	var next *float64
	for i := range actions {
		job := &actions[i]
		if job.Status == "pending" && (next == nil || job.DueAt < *next) {
			next = &job.DueAt
		}
	}
	return next
}

func (row *channelDoc) actionsFor(a Action) ([]WinnerAction, error) {
	recent, live := []WinnerAction{}, []WinnerAction{}
	for _, job := range row.Actions {
		if job.Status == "pending" || job.Status == "running" {
			live = append(live, job)
		} else {
			recent = append(recent, job)
		}
	}
	if a.Operation == "start" {
		d := row.State.Draw
		r, err := row.State.Find(d.RouletteID)
		if err != nil {
			return nil, err
		}
		item := r.item(d.Winner.ItemID)
		if item != nil && item.Action != nil && *item.Action != "" {
			if len(live) >= 100 {
				return nil, Error("Too many pending item actions")
			}
			live = append(live, WinnerAction{
				DrawID: d.ID, RouletteID: r.ID, ItemID: item.ID, Label: item.Label,
				Source: *item.Action, DueAt: d.EndsAt, Status: "pending", Actor: a.Actor,
			})
		}
	}
	return append(recent[max(0, len(recent)-100):], live...), nil
}

// Running is an irrevocable receipt. A lost response from an external
// action must not become a second invocation on the next poll.
func (s *Service) claim(ctx context.Context, id string) (*WinnerAction, error) {
	now := s.now()
	for range 20 {
		row, err := s.store.read(ctx, id, false)
		if err != nil || row == nil {
			return nil, err
		}
		var job *WinnerAction
		for j := range row.Actions {
			v := &row.Actions[j]
			if v.Status == "pending" && v.DueAt <= now {
				job = v
				break
			}
		}
		if job == nil {
			return nil, nil
		}
		job.Status = "running"
		job.StartedAt = &now
		ok, err := s.store.save(ctx, id, row.Revision, bson.M{"actions": row.Actions, "actionDueAt": actionDue(row.Actions)})
		if err != nil {
			return nil, err
		}
		if ok {
			return job, nil
		}
	}
	return nil, nil
}

type ExecuteWinner func(context.Context, string, WinnerAction) error

func (s *Service) runOne(ctx context.Context, id string, execute ExecuteWinner) error {
	if _, err := s.Snapshot(ctx, id); err != nil {
		return err
	}
	job, err := s.claim(ctx, id)
	if err != nil || job == nil {
		return err
	}
	status := "done"
	if err := execute(ctx, id, *job); err != nil {
		status = "failed"
		if s.log != nil {
			s.log.Error("Roulette winner action failed", core.Fields{"channelId": id, "drawId": job.DrawID})
		}
	}
	return s.store.finish(ctx, id, job.DrawID, status, s.now())
}

func (s *Service) RunDueActions(ctx, stop context.Context, execute ExecuteWinner) error {
	ids, err := s.store.due(ctx, "actionDueAt", s.now(), 4)
	if err != nil {
		return err
	}
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		if stop.Err() != nil {
			break
		}
		wg.Go(func() { errs[i] = s.runOne(ctx, id, execute) })
	}
	wg.Wait()
	return errors.Join(errs...)
}
