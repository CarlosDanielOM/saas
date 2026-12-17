package ast

import (
	"fmt"
	"math"
	"regexp"

	"dimacron/internal/doc"
)

// User levels (legacy 1..10 max-level semantics).
const (
	LevelEveryone    = 1
	LevelModerator   = 7
	LevelEditor      = 8
	LevelAdmin       = 9
	LevelBroadcaster = 10
)

// RoleTags are the tags an Identity may hold, in canonical order.
var RoleTags = []string{"everyone", "sub", "vip", "founder", "mod", "editor", "admin", "broadcaster"}

// IsRoleTag reports whether tag is a known role tag.
func IsRoleTag(tag string) bool {
	for _, t := range RoleTags {
		if t == tag {
			return true
		}
	}
	return false
}

// Identity is a resolved user identity: level plus every role tag (always
// including "everyone").
type Identity struct {
	Level  int      `json:"level"`
	Tags   []string `json:"tags"`
	UserID string   `json:"userId,omitempty"`
	Login  string   `json:"login,omitempty"`
}

// NewIdentity builds an identity; tags keep their order, then "everyone".
func NewIdentity(level int, tags []string, userID, login string) Identity {
	out := Identity{Level: level, UserID: userID, Login: Lower(login)}
	seen := map[string]bool{}
	for _, t := range append(append([]string(nil), tags...), "everyone") {
		if !seen[t] {
			seen[t] = true
			out.Tags = append(out.Tags, t)
		}
	}
	return out
}

// BroadcasterIdentity is the trusted identity of streamer-authored AST.
func BroadcasterIdentity() Identity {
	return NewIdentity(LevelBroadcaster, []string{"broadcaster"}, "", "")
}

// Has reports whether the identity holds tag.
func (id Identity) Has(tag string) bool {
	for _, t := range id.Tags {
		if t == tag {
			return true
		}
	}
	return false
}

// AuthorizationIdentity carries the serialized caller across timer boundaries.
// Its account fields are independent of the event's display identity.
type AuthorizationIdentity struct {
	Level  float64  `json:"level"`
	Tags   []string `json:"tags"`
	UserID string   `json:"userId,omitempty"`
	Login  string   `json:"login,omitempty"`
}

// UnmarshalJSON reads only exact keys and never coerces numbers to IDs.
// Malformed fields must not displace valid ones, including a named exclusion.
func (id *AuthorizationIdentity) UnmarshalJSON(data []byte) error {
	raw, err := doc.Parse(data)
	if err != nil {
		return err
	}
	fields := doc.Map(raw)
	*id = AuthorizationIdentity{Level: math.NaN()}
	if level, ok := fields["level"].(float64); ok {
		id.Level = level
	}
	if tags, ok := fields["tags"].([]any); ok {
		id.Tags = make([]string, 0, len(tags))
		for _, tag := range tags {
			if s, ok := tag.(string); ok {
				id.Tags = append(id.Tags, s)
			}
		}
	}
	id.UserID, _ = fields["userId"].(string)
	id.Login, _ = fields["login"].(string)
	return nil
}

// Keep an absent or invalid level eligible for fallback after another timer.
func (id AuthorizationIdentity) MarshalJSON() ([]byte, error) {
	type wire AuthorizationIdentity
	return doc.Marshal(wire(id))
}

var (
	identityUserID = regexp.MustCompile(`^[0-9]{1,20}$`)
	identityLogin  = regexp.MustCompile(`^[a-zA-Z0-9_]{1,25}$`)
)

// Authorization is the explicit AST authorization context. Origin is chat,
// llm or authored. It is data and is copied into timer snapshots.
type Authorization struct {
	Origin      string                 `json:"origin"`
	AuditOrigin string                 `json:"auditOrigin,omitempty"`
	Identity    *AuthorizationIdentity `json:"identity,omitempty"`
}

// ExecutionAuthorization is what a command reference executes with.
type ExecutionAuthorization struct {
	Origin   string   `json:"origin"` // chat | llm | authored
	Identity Identity `json:"identity"`
}

func clampLevel(level float64, fallback int) int {
	if math.IsNaN(level) || math.IsInf(level, 0) {
		return fallback
	}
	return int(max(1, min(LevelBroadcaster, level)))
}

// ParseIdentity safely rehydrates a serialized identity: unknown tags are
// dropped and the level is clamped to 1..10; nil yields the fallback level.
func ParseIdentity(raw *AuthorizationIdentity, fallbackLevel int) Identity {
	if raw == nil {
		return NewIdentity(fallbackLevel, nil, "", "")
	}
	var tags []string
	for _, t := range raw.Tags {
		if IsRoleTag(t) {
			tags = append(tags, t)
		}
	}
	userID, login := raw.UserID, raw.Login
	if !identityUserID.MatchString(userID) {
		userID = ""
	}
	if !identityLogin.MatchString(login) {
		login = ""
	}
	return NewIdentity(clampLevel(raw.Level, fallbackLevel), tags, userID, login)
}

// ResolveReferenceAuthorization decides what a nested #(command) runs as.
// Authored AST (permissions skipped) runs as the broadcaster; LLM AST keeps
// the requesting chatter's identity, never inferred from badges.
func ResolveReferenceAuthorization(ec *ExecutionContext) ExecutionAuthorization {
	if ec.SkipFunctionPermissions {
		return ExecutionAuthorization{Origin: "authored", Identity: BroadcasterIdentity()}
	}
	fallback := max(1, min(LevelBroadcaster, ec.UserLevel))
	var raw *AuthorizationIdentity
	if ec.Authorization != nil {
		raw = ec.Authorization.Identity
	}
	return ExecutionAuthorization{Origin: "llm", Identity: ParseIdentity(raw, fallback)}
}

// PermissionDeniedMessage is the in-band refusal for a gated function. It
// starts with "Error:" so AI tool callers classify it as a failure.
func PermissionDeniedMessage(name string, required, actual int) string {
	names := map[int]string{7: "moderator", 8: "editor", 9: "admin", 10: "broadcaster"}
	requiredName, ok := names[required]
	if !ok {
		requiredName = fmt.Sprintf("level %d", required)
	}
	return fmt.Sprintf("Error: permission denied - '%s' requires %s permissions (userlevel %d), but the requesting user only has userlevel %d. Do not retry this action; explain to the user that someone with the required role has to do it.", name, requiredName, required, actual)
}

var authoredModeratorBadges = map[string]bool{"moderator": true, "lead_mod": true, "lead_moderator": true, "mod": true}

// AuthoredUserLevel resolves the level of streamer-authored AST: the
// provided level raised to 7 for moderator badges; without a provided
// level, 10 when the event has no chatter, else the badge level.
func AuthoredUserLevel(eventData map[string]any, provided *int) int {
	inferred := 1
	for _, m := range badgeList(eventData["badges"]) {
		if authoredModeratorBadges[Lower(firstText(m["set_id"], m["id"]))] {
			inferred = LevelModerator
			break
		}
	}
	if provided != nil {
		if *provided > inferred {
			return *provided
		}
		return inferred
	}
	if truthy(eventData["chatter_user_id"]) || truthy(eventData["chatter_user_login"]) || truthy(eventData["chatter_user_name"]) {
		return inferred
	}
	return LevelBroadcaster
}

// badgeList reads a badges array from decoded or hand-built event data.
func badgeList(v any) []map[string]any {
	switch list := v.(type) {
	case []map[string]any:
		return list
	case []any:
		out := make([]map[string]any, 0, len(list))
		for _, b := range list {
			m, _ := b.(map[string]any)
			out = append(out, m)
		}
		return out
	}
	return nil
}

// truthy is JS Boolean(value) for decoded JSON data.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil, Null, *Null:
		return false
	case string:
		return x != ""
	case bool:
		return x
	}
	if f, ok := asFloat(v); ok {
		return f != 0 && !math.IsNaN(f)
	}
	return true
}

// firstText returns String() of the first truthy value, or the empty string.
func firstText(values ...any) string {
	for _, v := range values {
		if truthy(v) {
			return JSString(v)
		}
	}
	return ""
}
