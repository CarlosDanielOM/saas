package roles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	pendingAnnouncementsKeyPrefix = "twitch:temporary-roles:pending-announcements"
	pendingAnnouncementsTTL       = 14 * 24 * time.Hour
	compressionThreshold          = 5
)

// PendingAnnouncementPayload is the JSON item pushed to the per-channel list.
type PendingAnnouncementPayload struct {
	Role      string `json:"role"`
	Username  string `json:"username"`
	UserID    string `json:"userID"`
	RemovedAt string `json:"removedAt"`
}

// FlushResult reports how many unique users had announcements sent.
type FlushResult struct {
	Sent int
}

// Announcer enqueues and flushes temporary-role removal announcements.
type Announcer struct {
	env    *platform.Env
	cache  Cache
	sender *Sender
}

// NewAnnouncer creates an announcer over the shared cache and chat sender.
func NewAnnouncer(env *platform.Env, cache Cache, sender *Sender) *Announcer {
	if sender == nil {
		sender = NewSender(env, nil)
	}
	return &Announcer{env: env, cache: cache, sender: sender}
}

// PendingAnnouncementsKey returns the per-channel list key.
func PendingAnnouncementsKey(channelID string) string {
	return pendingAnnouncementsKeyPrefix + ":" + channelID
}

// NormalizeLogin ports normalizeLogin: trim, strip leading @ characters and
// lowercase using native UTF-8 string operations.
func NormalizeLogin(value string) string {
	trimmed := jsTrim(value)
	trimmed = strings.TrimLeft(trimmed, "@")
	return strings.ToLower(trimmed)
}

// BuildSingleRemovalMessage returns the single-user removal chat line.
func BuildSingleRemovalMessage(role string, username string) string {
	normalized := NormalizeLogin(username)
	mention := "User"
	if normalized != "" {
		mention = "@" + normalized
	}
	if role == RoleVIP {
		return mention + " has been removed from VIP"
	}
	return mention + " has been removed from moderator"
}

// BuildCompressedRemovalMessage returns the batched removal chat line.
func BuildCompressedRemovalMessage(role string, count int) string {
	if role == RoleVIP {
		return fmt.Sprintf("%d users were removed from VIP", count)
	}
	return fmt.Sprintf("%d users were removed from moderator", count)
}

func (a *Announcer) now() time.Time {
	if a != nil && a.env != nil && a.env.Clock != nil {
		return a.env.Clock.Now()
	}
	return time.Now()
}

// Enqueue appends one normalized removal announcement to the channel list and
// refreshes its 14-day TTL.
func (a *Announcer) Enqueue(ctx context.Context, channelID, role, username, userID string) error {
	if a == nil || a.cache == nil {
		return errors.New("roles: cache is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	payload := PendingAnnouncementPayload{
		Role:      role,
		Username:  NormalizeLogin(username),
		UserID:    jsTrim(userID),
		RemovedAt: isoTimestamp(a.now()),
	}
	encoded, err := marshalJSONNoEscape(payload)
	if err != nil {
		return err
	}
	key := PendingAnnouncementsKey(channelID)
	if err := a.cache.RPush(ctx, key, string(encoded)); err != nil {
		return err
	}
	return a.cache.Expire(ctx, key, pendingAnnouncementsTTL)
}

// Flush drains one channel's pending announcements grouped by role. It mirrors
// the baseline: malformed items are skipped, duplicate logins collapse in first
// occurrence order, more than five users compress to one line, and any chat
// failure returns before deleting the list key so a later live flush retries.
func (a *Announcer) Flush(ctx context.Context, channelID string) (FlushResult, error) {
	if a == nil || a.cache == nil {
		return FlushResult{}, errors.New("roles: cache is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	key := PendingAnnouncementsKey(channelID)
	rawItems, err := a.cache.LRange(ctx, key)
	if err != nil {
		return FlushResult{}, err
	}
	if len(rawItems) == 0 {
		return FlushResult{}, nil
	}
	vipUsers := newOrderedLogins()
	moderatorUsers := newOrderedLogins()
	for _, raw := range rawItems {
		var parsed map[string]any
		if json.Unmarshal([]byte(raw), &parsed) != nil || parsed == nil {
			continue
		}
		role := doc.String(parsed, "role")
		if role != RoleVIP && role != RoleModerator {
			continue
		}
		login := NormalizeLogin(doc.String(parsed, "username"))
		if login == "" {
			login = NormalizeLogin(doc.String(parsed, "userID"))
		}
		if login == "" {
			continue
		}
		if role == RoleVIP {
			vipUsers.add(login)
		} else {
			moderatorUsers.add(login)
		}
	}
	if err := a.sendRoleRemovalBatch(ctx, channelID, RoleVIP, vipUsers.items); err != nil {
		return FlushResult{}, err
	}
	if err := a.sendRoleRemovalBatch(ctx, channelID, RoleModerator, moderatorUsers.items); err != nil {
		return FlushResult{}, err
	}
	if err := a.cache.Del(ctx, key); err != nil {
		return FlushResult{}, err
	}
	return FlushResult{Sent: len(vipUsers.items) + len(moderatorUsers.items)}, nil
}

func (a *Announcer) sendRoleRemovalBatch(ctx context.Context, channelID, role string, users []string) error {
	if len(users) == 0 {
		return nil
	}
	if len(users) > compressionThreshold {
		response := a.sender.SendChatMessage(ctx, channelID, BuildCompressedRemovalMessage(role, len(users)))
		if response.Error {
			message := response.Message
			if message == "" {
				message = "Failed sending compressed role removal message"
			}
			return errors.New(message)
		}
		return nil
	}
	for _, user := range users {
		response := a.sender.SendChatMessage(ctx, channelID, BuildSingleRemovalMessage(role, user))
		if response.Error {
			message := response.Message
			if message == "" {
				message = "Failed sending role removal message"
			}
			return errors.New(message)
		}
	}
	return nil
}

type orderedLogins struct {
	seen  map[string]struct{}
	items []string
}

func newOrderedLogins() *orderedLogins {
	return &orderedLogins{seen: make(map[string]struct{})}
}

func (o *orderedLogins) add(login string) {
	if _, ok := o.seen[login]; ok {
		return
	}
	o.seen[login] = struct{}{}
	o.items = append(o.items, login)
}
