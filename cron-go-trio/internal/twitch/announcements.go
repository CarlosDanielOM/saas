package twitch

import "context"

// AnnouncementState contains only the chat and account-health decisions.
// Never use these defaults for authorization. Account requires explicit true.
type AnnouncementState struct {
	ChatEnabled         bool
	Actived             bool
	HasPermissions      bool
	HasRefreshToken     bool
	UpToDatePermissions bool
}

// AnnouncementState preserves the asymmetric string checks in
// chat_announcement_events.ts when a fenced account hash is partial.
func (c *Client) AnnouncementState(ctx context.Context, id string) (*AnnouncementState, error) {
	hash, err := c.accountHash(ctx, id)
	if err != nil || hash == nil {
		return nil, err
	}
	return &AnnouncementState{
		ChatEnabled:         hash["chat_enabled"] != "false",
		Actived:             hash["actived"] != "false",
		HasPermissions:      hash["has_permissions"] == "true",
		HasRefreshToken:     hash["refresh_token"] != "",
		UpToDatePermissions: hash["up_to_date_permissions"] != "false",
	}, nil
}
