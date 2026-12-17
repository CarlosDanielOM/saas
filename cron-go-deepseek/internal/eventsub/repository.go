package eventsub

import "context"

// Repository is the thin MongoDB boundary used by the reconciliation engine
// and EventSub client. Collection/field semantics belong to the adapter; this
// package decides what to read and write.
type Repository interface {
	// ActiveUsers returns lean users documents matching the twitch
	// $elemMatch eligibility query with only the accounts field projected.
	ActiveUsers(ctx context.Context) ([]map[string]any, error)

	// UpsertRemote inserts or updates a subscription keyed by its event id with
	// Mongoose setDefaultsOnInsert defaults, returning the stored document.
	UpsertRemote(ctx context.Context, id string, set map[string]any) (map[string]any, error)

	// FindStaleCanonical finds a local canonical bits subscription whose id is
	// not in remoteIDs.
	FindStaleCanonical(ctx context.Context, channelID string, remoteIDs []string) (map[string]any, error)

	// UpdateLegacyConfig updates all legacy bits documents of a channel with
	// the preserved configuration map.
	UpdateLegacyConfig(ctx context.Context, channelID string, config map[string]any) error

	// DeleteByID deletes one eventsub document by its Twitch subscription id.
	DeleteByID(ctx context.Context, id string) error

	// FindLocalByChannelIDs returns lean eventsub documents for the channels.
	FindLocalByChannelIDs(ctx context.Context, channelIDs []string) ([]map[string]any, error)

	// SetRemoteMissingSince updates remote_missing_since for one subscription
	// id.
	SetRemoteMissingSince(ctx context.Context, id string, value any) error

	// DeleteMissingLocal deletes the document matching id and the exact
	// remote_missing_since value.
	DeleteMissingLocal(ctx context.Context, id string, expected any) (int64, error)

	// DeleteManyByObjectIDs deletes local duplicate documents by _id.
	DeleteManyByObjectIDs(ctx context.Context, ids []any) (int64, error)

	// RaidPreference returns the raid_subscription_preferences row for _id, or
	// nil when absent.
	RaidPreference(ctx context.Context, preferenceID string) (map[string]any, error)

	// RaidDeletedExists reports whether _id exists with deleted:true.
	RaidDeletedExists(ctx context.Context, preferenceID string) (bool, error)

	// FindOneLocal returns one local subscription matching channelID and type.
	FindOneLocal(ctx context.Context, channelID, typ string) (map[string]any, error)

	// FindLocalByType returns local subscriptions matching channelID and the
	// type list.
	FindLocalByType(ctx context.Context, channelID string, types []string) ([]map[string]any, error)

	// UpdateByObjectID updates one local document by _id and returns the new
	// document.
	UpdateByObjectID(ctx context.Context, objectID any, set map[string]any) (map[string]any, error)

	// FindByChannelTypeVersion returns local subscriptions for channel, type
	// and version.
	FindByChannelTypeVersion(ctx context.Context, channelID, typ, version string) ([]map[string]any, error)
}
