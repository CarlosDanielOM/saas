package eventsub

import (
	"context"
	"slices"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func (p *pass) migrate(ctx context.Context, remote []bson.M) ([]bson.M, error) {
	var ids, channels []string
	seen := map[string]bool{}
	for _, row := range remote {
		ids = append(ids, doc.String(row, "id"))
		kind, id := doc.String(row, "type"), channel(row)
		isLegacy := slices.Contains(legacy, kind)
		if p.channels.names[id] == "" || (!isLegacy && kind != bits) {
			continue
		}
		if err := p.guard(ctx); err != nil {
			return nil, err
		}
		if isLegacy && !seen[id] {
			seen[id] = true
			channels = append(channels, id)
		}
		if err := p.repo.upsert(ctx, payload(row, id, p.channels.names[id], bson.M{"remote_missing_since": nil})); err != nil {
			return nil, err
		}
	}
	if len(channels) == 0 {
		return remote, nil
	}
	for _, id := range channels {
		if err := p.guard(ctx); err != nil {
			return nil, err
		}
		if err := p.migrateChannel(ctx, id, ids); err != nil {
			return nil, err
		}
	}
	return p.list(ctx)
}

func (p *pass) migrateChannel(ctx context.Context, id string, ids []string) error {
	oldFilter := bson.M{"channelID": id, "type": bson.M{"$in": legacy}}
	stale, err := p.repo.one(ctx, bson.M{"channelID": id, "type": bits, "id": bson.M{"$nin": ids}})
	if err != nil {
		return err
	}
	if stale != nil {
		if err := p.repo.set(ctx, oldFilter, config(stale), true); err != nil {
			return err
		}
		if err := p.guard(ctx); err != nil {
			return err
		}
		if _, err := p.repo.remove(ctx, bson.M{"id": stale["id"]}, false); err != nil {
			return err
		}
	}
	canonical, err := p.repo.one(ctx, bson.M{"channelID": id, "type": bits})
	if err != nil {
		return err
	}
	old, err := p.repo.find(ctx, oldFilter)
	if err != nil || len(old) == 0 {
		return err
	}
	cfg := bitsConfig(canonical, old)
	if canonical == nil {
		problem, err := p.subscribe(ctx, id, template{kind: bits, version: "1"}, cfg, false)
		if err != nil {
			return err
		}
		if problem != "" {
			p.result.Errors = append(p.result.Errors, id+":bits-migration: "+problem)
			return nil
		}
		p.result.SubscriptionsCreated++
	} else {
		if err := p.repo.set(ctx, bson.M{"_id": canonical["_id"]}, cfg, false); err != nil {
			return err
		}
	}
	// No legacy removal until the canonical configuration has been accepted.
	for _, row := range old {
		ok, err := p.unsubscribe(ctx, doc.String(row, "id"))
		if err != nil {
			return err
		}
		if ok {
			p.result.RemoteSubscriptionsRemoved++
		} else {
			p.result.Errors = append(p.result.Errors, id+":bits-migration: Failed to remove "+doc.String(row, "type"))
		}
	}
	return nil
}
