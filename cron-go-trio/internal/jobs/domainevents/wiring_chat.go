package domainevents

import "dimacron/internal/announcements"

func init() {
	Bind("chat-announcements-v1", announcements.Chat)
	Bind("account-health-notifications-v1", announcements.Health)
}
