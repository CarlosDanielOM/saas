package polar

import (
	"context"
	"regexp"

	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Source is the journal source of signed Polar webhooks.
const Source = "polar-webhook"

var objectIDHex = regexp.MustCompile(`^[a-fA-F0-9]{24}$`)

// ResolveOwner ports resolveDomainEventOwner. The external ID must be the
// provider-verified Polar external customer ID, never user input.
func ResolveOwner(ctx context.Context, users Users, subject bson.M, externalOwnerID, legacyTwitchChannelID string) (string, error) {
	kind, _ := subject["kind"].(string)
	provider, _ := subject["provider"].(string)
	id, _ := subject["id"].(string)
	switch {
	case kind == "streaming-account":
		u, err := users.FindByTwitch(ctx, provider, id, "")
		if err != nil || u == nil {
			return "", err
		}
		return u.ID.Hex(), nil
	case kind == "customer" && provider == "polar":
		linked, err := users.FindLinked(ctx, id)
		if err != nil {
			return "", err
		}
		if linked != nil {
			return linked.ID.Hex(), nil
		}
		if externalOwnerID != "" && objectIDHex.MatchString(externalOwnerID) {
			oid, err := bson.ObjectIDFromHex(externalOwnerID)
			if err != nil {
				return "", nil
			}
			u, err := users.FindByID(ctx, oid, false)
			if err != nil || u == nil {
				return "", err
			}
			if u.CustomerID == "" || u.CustomerID == id {
				return u.ID.Hex(), nil
			}
			return "", nil
		}
		if legacyTwitchChannelID != "" {
			u, err := users.FindByTwitch(ctx, "twitch", legacyTwitchChannelID, id)
			if err != nil || u == nil {
				return "", err
			}
			return u.ID.Hex(), nil
		}
	}
	return "", nil
}

// Owner loads the event owner: the journaled owner, else the Polar producer's
// customer resolution. Both failures are recoverable prerequisites.
func (d *Deps) Owner(ctx context.Context, e domain.Event) (*User, error) {
	ownerID := e.OwnerUserID
	if ownerID == "" && e.Subject["kind"] == "customer" {
		external, _ := e.Metadata["externalCustomerId"].(string)
		legacy, _ := e.Metadata["legacyTwitchChannelId"].(string)
		resolved, err := ResolveOwner(ctx, d.Users, e.Subject, external, legacy)
		if err != nil {
			return nil, err
		}
		ownerID = resolved
	}
	if ownerID == "" {
		return nil, domain.Missing("owner:polar customer mapping unresolved")
	}
	oid, err := bson.ObjectIDFromHex(ownerID)
	if err != nil {
		return nil, domain.Missing("owner:Polar owner no longer exists")
	}
	u, err := d.Users.FindByID(ctx, oid, false)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, domain.Missing("owner:Polar owner no longer exists")
	}
	return u, nil
}
