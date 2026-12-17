package polarevents

import (
	"context"

	"dimacron/internal/doc"
	"dimacron/internal/domain"
)

// GetOwner resolves event.ownerUserId, or the provider-verified Polar customer
// mapping for retained events without a pinned owner, then loads the canonical
// users document. Missing ownership is a repairable prerequisite; nothing is
// created or remapped.
func (c *Client) GetOwner(ctx context.Context, event domain.Envelope) (domain.PolarOwner, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ownerID := event.OwnerUserID
	if ownerID == "" {
		resolved, err := c.resolveOwner(ctx, event)
		if err != nil {
			return domain.PolarOwner{}, err
		}
		ownerID = resolved
	}
	if ownerID == "" {
		return domain.PolarOwner{}, &domain.PrerequisiteMissingError{Prerequisite: "owner:polar customer mapping unresolved"}
	}
	owner, found, err := c.plans().FindOwnerByID(ctx, ownerID)
	if err != nil {
		return domain.PolarOwner{}, err
	}
	if !found || owner == nil {
		return domain.PolarOwner{}, &domain.PrerequisiteMissingError{Prerequisite: "owner:Polar owner no longer exists"}
	}
	return *owner, nil
}

// resolveOwner ports polarWebhookProducer.resolveOwner ->
// resolveDomainEventOwner for customer subjects. Explicit external owner IDs
// are only used when they are existing internal-object-id users whose Polar
// link is empty or matches the subject; a valid conflicting/missing explicit
// ID never falls through to legacy Twitch metadata.
func (c *Client) resolveOwner(ctx context.Context, event domain.Envelope) (string, error) {
	if event.Subject == nil || event.Subject.Kind != "customer" || event.Subject.Provider != "polar" {
		return "", nil
	}
	subjectID := event.Subject.ID
	linkedID, found, err := c.plans().FindOwnerIDByCustomerID(ctx, subjectID)
	if err != nil {
		return "", err
	}
	if found {
		return linkedID, nil
	}
	externalOwnerID := ""
	if value := doc.Get(event.Metadata, "externalCustomerId"); value != nil {
		if text, ok := value.(string); ok {
			externalOwnerID = text
		}
	}
	if externalOwnerID != "" && isObjectIDHex(externalOwnerID) {
		link, linkFound, linkErr := c.plans().FindOwnerLinkByID(ctx, externalOwnerID)
		if linkErr != nil {
			return "", linkErr
		}
		if !linkFound || link == nil {
			return "", nil
		}
		if link.PolarCustomerID == "" || link.PolarCustomerID == subjectID {
			return link.ID, nil
		}
		return "", nil
	}
	legacyChannelID := ""
	if value := doc.Get(event.Metadata, "legacyTwitchChannelId"); value != nil {
		if text, ok := value.(string); ok {
			legacyChannelID = text
		}
	}
	if legacyChannelID != "" {
		legacyOwnerID, legacyFound, legacyErr := c.plans().FindOwnerIDByLegacyTwitch(ctx, legacyChannelID, subjectID)
		if legacyErr != nil {
			return "", legacyErr
		}
		if legacyFound {
			return legacyOwnerID, nil
		}
		return "", nil
	}
	return "", nil
}

func isObjectIDHex(value string) bool {
	if len(value) != 24 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			continue
		}
		return false
	}
	return true
}
