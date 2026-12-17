package twitch

import (
	"context"
	"testing"
)

func TestAnnouncementStatePartialHash(t *testing.T) {
	ctx := context.Background()
	healthy := AnnouncementState{
		Actived: true, ChatEnabled: true, UpToDatePermissions: true,
		HasPermissions: true, HasRefreshToken: true,
	}
	for _, field := range []string{"actived", "chat_enabled", "up_to_date_permissions", "has_permissions"} {
		for _, value := range []string{"missing", "false", "true", "FALSE"} {
			t.Run(field+"/"+value, func(t *testing.T) {
				h := newHarness(t)
				hash := map[string]string{
					"id": "42", "refresh_token": "present", "has_permissions": "true",
					"actived": "true", "chat_enabled": "true", "up_to_date_permissions": "true",
				}
				if value == "missing" {
					delete(hash, field)
				} else {
					hash[field] = value
				}
				h.kv.setHash(accountDataKey("42"), hash)
				want := healthy
				switch field {
				case "actived":
					want.Actived = value != "false"
				case "chat_enabled":
					want.ChatEnabled = value != "false"
				case "up_to_date_permissions":
					want.UpToDatePermissions = value != "false"
				case "has_permissions":
					want.HasPermissions = value == "true"
				}
				got, err := h.c.AnnouncementState(ctx, "42")
				if err != nil || got == nil || *got != want {
					t.Fatalf("announcement flags = %+v, %v, want %+v", got, err, want)
				}
				acct, err := h.c.Account(ctx, "42")
				if err != nil || acct == nil {
					t.Fatalf("account lookup failed: %v", err)
				}
				strict := map[string]bool{
					"actived": acct.Actived, "chat_enabled": acct.ChatEnabled,
					"up_to_date_permissions": acct.UpToDatePermissions, "has_permissions": acct.HasPermissions,
				}
				if strict[field] != (value == "true") {
					t.Fatalf("ordinary Account changed its authorization default for %s", field)
				}
			})
		}
	}
}
