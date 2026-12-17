package growth

import (
	"context"
	"maps"
	"slices"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func idString(v any) string {
	if oid, ok := v.(bson.ObjectID); ok {
		return oid.Hex()
	}
	return text(v)
}

func plan(v any) string {
	if s := text(v); in(s, "free premium pro") {
		return s
	}
	return ""
}

func broadcaster(u M, platform, id string, strict bool) M {
	for _, entry := range doc.Array(u, "accounts") {
		a := doc.Map(entry)
		role := a["account_role"]
		if a["type"] == platform && a["id"] == id && role != "bot" && (!strict || role == nil || role == "broadcaster") {
			return a
		}
	}
	return nil
}

func resolveOwner(k ownerKey, users []M) owner {
	var match, pinned M
	for _, u := range users {
		if k.pinned != "" && idString(u["_id"]) == k.pinned {
			pinned = u
		}
		linked := u["polar_sh_customer_id"] == k.customer
		if k.channel != "" {
			linked = broadcaster(u, "twitch", k.channel, false) != nil
		}
		if linked {
			if match != nil {
				return owner{}
			}
			match = u
		}
	}
	if k.pinned != "" {
		if pinned == nil || match != nil && idString(match["_id"]) != k.pinned || doc.Truthy(pinned["polar_sh_customer_id"]) && pinned["polar_sh_customer_id"] != k.customer {
			return owner{}
		}
		match = pinned
	}
	if match == nil || k.channel != "" && match["polar_sh_customer_id"] != k.customer {
		return owner{}
	}
	tier := plan(match["plan_tier"])
	if tier == "" {
		tier = "unknown"
	}
	return owner{idString(match["_id"]), tier}
}

type cachedOwner struct {
	user  owner
	until time.Time
}

func (m *commercialDB) resolve(ctx context.Context, keys map[ownerKey]bool) (map[ownerKey]owner, error) {
	now := m.now()
	out := map[ownerKey]owner{}
	var missing []ownerKey
	channels, customers, pinned := map[string]bool{}, map[string]bool{}, map[bson.ObjectID]bool{}
	for k := range keys {
		if c, ok := m.cache[k]; ok && now.Before(c.until) {
			out[k] = c.user
			continue
		}
		missing = append(missing, k)
		if k.channel != "" {
			channels[k.channel] = true
			continue
		}
		customers[k.customer] = true
		if oid, err := bson.ObjectIDFromHex(k.pinned); err == nil {
			pinned[oid] = true
		}
	}
	if len(missing) == 0 {
		return out, nil
	}
	// Each page belongs to a single source. Keep bot accounts out of the
	// candidate set, and only fetch account information for channel lookups.
	fields := M{"_id": 1, "polar_sh_customer_id": 1, "plan_tier": 1}
	var filter M
	if len(channels) > 0 {
		filter = M{"accounts": M{"$elemMatch": M{"type": "twitch", "id": M{"$in": slices.Collect(maps.Keys(channels))}, "account_role": M{"$ne": "bot"}}}}
		fields["accounts.id"], fields["accounts.type"], fields["accounts.account_role"] = 1, 1, 1
	} else {
		alternatives := bson.A{M{"polar_sh_customer_id": M{"$in": slices.Collect(maps.Keys(customers))}}}
		if len(pinned) > 0 {
			alternatives = append(alternatives, M{"_id": M{"$in": slices.Collect(maps.Keys(pinned))}})
		}
		filter = M{"$or": alternatives}
	}
	users, err := find(ctx, m.db.Collection("users"), filter, options.Find().SetProjection(fields), 5*time.Second)
	if err != nil {
		return nil, err
	}
	if len(m.cache) > 10000 {
		clear(m.cache)
	}
	for _, k := range missing {
		u := resolveOwner(k, users)
		out[k] = u
		m.cache[k] = cachedOwner{u, now.Add(time.Minute)}
	}
	return out, nil
}

func (m *commercialDB) veto(ctx context.Context, refs map[string]bool) (map[string]bool, error) {
	blocked := map[string]bool{}
	if len(refs) == 0 {
		return blocked, nil
	}
	keys := map[string]string{}
	for ref := range refs {
		keys[vetoKey(ref)] = ref
	}
	results, err := find(ctx, m.db.Collection(preferences), M{"_id": M{"$in": slices.Collect(maps.Keys(keys))}, "blocked": true}, options.Find().SetProjection(M{"_id": 1}), 2*time.Second)
	if err != nil {
		return nil, err
	}
	for _, r := range results {
		blocked[keys[text(r["_id"])]] = true
	}
	return blocked, nil
}
