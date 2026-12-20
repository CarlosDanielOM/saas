package aiusagereceipts

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sync/errgroup"

	"dimacron/internal/core"
	"dimacron/internal/usage"
)

const groupConcurrency = 8

type item struct {
	raw, channel string
	invalid      bool
	out          usage.ReceiptOutcome
	finish       func(error)
}

type customer struct{ channel, id string }
type group struct {
	receipts []usage.QueuedReceipt
	items    []*item
}

// Persist in claim order under one ledger lock per customer. Group workers
// only touch their own slots. The parent settles those slots in queue order.
func (w *worker) write(ctx context.Context, g *group) error {
	if w.stopped() || ctx.Err() != nil {
		return nil
	}
	for i, it := range g.items {
		it.finish = core.BeginWorkerItem(w.env, g.receipts[i].EnqueuedAt)
	}
	first := &g.receipts[0]
	outcomes, err := unit(w, ctx, func(ctx context.Context) ([]usage.ReceiptOutcome, error) {
		// Resolve the current plan in the ledger, inside its write lock.
		return w.persist(ctx, first.ChannelID, first.CustomerID, "", g.receipts)
	})
	if errors.Is(err, errUnitTimeout) {
		return err
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if err == nil && len(outcomes) != len(g.items) {
		return errors.New("receipt ledger returned incomplete outcomes")
	}
	for i, it := range g.items {
		if err != nil {
			it.out.Err = err
			continue
		}
		it.out = outcomes[i]
		if it.out.Err == nil {
			switch it.out.Result {
			case usage.Inserted, usage.Duplicate, usage.Expired:
			default:
				return errors.New("receipt ledger returned an unknown outcome")
			}
		}
	}
	return nil
}

func (w *worker) writeGroups(ctx context.Context, groups []*group) error {
	if len(groups) == 1 {
		return w.write(ctx, groups[0])
	}
	workers, ctx := errgroup.WithContext(ctx)
	workers.SetLimit(groupConcurrency)
	for _, g := range groups {
		if w.stopped() || ctx.Err() != nil {
			break
		}
		workers.Go(func() error { return w.write(ctx, g) })
	}
	return workers.Wait()
}

func (w *worker) process(ctx context.Context, owner string, raws []string, c *counts, last bool, stopHeartbeat context.CancelFunc) (bool, bool, error) {
	items := make([]item, len(raws))
	byCustomer := make(map[customer]*group)
	var groups []*group
	for i, raw := range raws {
		it := &items[i]
		it.raw = raw
		if w.stopped() || ctx.Err() != nil {
			continue
		}
		receipt, valid := usage.ParseQueuedReceipt(raw)
		it.channel, it.invalid = receipt.ChannelID, !valid
		if !valid {
			it.finish = core.BeginWorkerItem(w.env, receipt.EnqueuedAt)
			continue
		}
		key := customer{receipt.ChannelID, receipt.CustomerID}
		g := byCustomer[key]
		if g == nil {
			g = &group{}
			if len(groups) == 0 {
				// A burst often contains just one customer.
				g.receipts = make([]usage.QueuedReceipt, 0, len(raws))
				g.items = make([]*item, 0, len(raws))
			}
			byCustomer[key] = g
			groups = append(groups, g)
		}
		g.receipts = append(g.receipts, receipt)
		g.items = append(g.items, it)
	}

	err := w.writeGroups(ctx, groups)
	var decisions []int64
	// A clean final chunk can release the queue in its acknowledgement.
	// Keep ownership across retries, deferrals and partial shutdown.
	if err == nil {
		for _, it := range items {
			if it.finish == nil || it.invalid || it.out.Err != nil {
				last = false
				break
			}
		}
		// The final script checks ownership and deletes the lease atomically.
		// A renewal during its reply could confuse release with lease loss.
		if last {
			stopHeartbeat()
		}
		decisions, err = w.settle(ctx, owner, items, last)
	}
	retried := false
	for i, it := range items {
		if it.finish == nil {
			continue
		}
		c.processed++
		if err != nil {
			it.finish(core.ErrPassFailed)
			continue
		}
		switch decisions[i] {
		case -1:
			c.deferred++
			it.finish(core.ErrPassFailed)
			continue
		case usage.FailDead:
			core.WorkerDeadAdded(w.env, 1)
		case usage.FailRequeued:
			retried = true
			core.WorkerRetry(w.env)
		}
		switch {
		case it.invalid:
			c.invalid++
			it.finish(core.ErrPassFailed)
		case it.out.Err != nil:
			c.failed++
			it.finish(core.ErrPassFailed)
			w.env.Log.Error("Receipt persistence failed; requeued or retained in dead letters",
				core.Fields{"worker": "ai_usage_receipts", "channelID": it.channel, "error": fmt.Sprintf("%T", it.out.Err)})
		default:
			switch it.out.Result {
			case usage.Inserted:
				c.inserted++
			case usage.Duplicate:
				c.duplicates++
			case usage.Expired:
				c.expired++
			}
			it.finish(nil)
		}
	}
	return retried, last && err == nil, err
}
