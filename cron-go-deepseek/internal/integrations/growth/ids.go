package growth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode"
	"unicode/utf8"
)

const minHMACKeyBytes = 32
const maxRawIDLength = 512

// GrowthValidationError mirrors GrowthValidationError in events.ts: it never
// echoes the submitted value.
type GrowthValidationError struct {
	Field   string
	Message string
}

func (e *GrowthValidationError) Error() string { return e.Field + ": " + e.Message }

func validationFail(field, message string) error {
	return &GrowthValidationError{Field: field, Message: message}
}

// GrowthIDs derives pseudonymous refs and stable event IDs with domain-separated
// HMAC-SHA256 over length-prefixed UTF-8 frames.
type GrowthIDs struct {
	key []byte
}

// NewGrowthIDs validates the HMAC key and creates the ID helper.
func NewGrowthIDs(hmacKey string) (*GrowthIDs, error) {
	if len(hmacKey) < minHMACKeyBytes {
		return nil, validationFail("hmacKey", "must be at least 32 bytes")
	}
	return &GrowthIDs{key: []byte(hmacKey)}, nil
}

func growthTrimmed(v string) bool {
	return strings.TrimFunc(v, func(r rune) bool {
		return unicode.IsSpace(r) || r == '\uFEFF'
	}) == v
}

func growthRawID(field, value string) (string, error) {
	if value == "" || !utf8.ValidString(value) || utf8.RuneCountInString(value) > maxRawIDLength ||
		!growthTrimmed(value) || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return "", validationFail(field, "must be a well-formed string of 1 to 512 characters without control characters or outer spaces")
	}
	return value, nil
}

func growthPlatformOf(field, value string) (string, error) {
	if value != "twitch" && value != "kick" {
		return "", validationFail(field, "must be twitch or kick")
	}
	return value, nil
}

func strPtr(v string) *string { return &v }

func (ids *GrowthIDs) mac(domain string, parts ...*string) string {
	framedParts := make([]*string, 0, len(parts)+1)
	prefix := "dima-growth/v1/" + domain
	framedParts = append(framedParts, &prefix)
	framedParts = append(framedParts, parts...)
	mac := hmac.New(sha256.New, ids.key)
	mac.Write(growthFrame(framedParts))
	return hex.EncodeToString(mac.Sum(nil))
}

// AnonRef returns the pseudonymous visitor ref.
func (ids *GrowthIDs) AnonRef(anonID string) (string, error) {
	v, err := growthRawID("anonId", anonID)
	if err != nil {
		return "", err
	}
	return ids.mac("anon", &v), nil
}

// CreatorRef returns the pseudonymous creator ref for an internal owner ID.
func (ids *GrowthIDs) CreatorRef(ownerID string) (string, error) {
	v, err := growthRawID("ownerId", ownerID)
	if err != nil {
		return "", err
	}
	return ids.mac("creator", &v), nil
}

// ChannelRef returns the pseudonymous channel ref for a platform channel ID.
func (ids *GrowthIDs) ChannelRef(platform, channelID string) (string, error) {
	p, err := growthPlatformOf("platform", platform)
	if err != nil {
		return "", err
	}
	c, err := growthRawID("channelId", channelID)
	if err != nil {
		return "", err
	}
	return ids.mac("channel", &p, &c), nil
}

// StreamRef returns the pseudonymous stream ref.
func (ids *GrowthIDs) StreamRef(platform, channelID, streamID string) (string, error) {
	p, err := growthPlatformOf("platform", platform)
	if err != nil {
		return "", err
	}
	c, err := growthRawID("channelId", channelID)
	if err != nil {
		return "", err
	}
	s, err := growthRawID("streamId", streamID)
	if err != nil {
		return "", err
	}
	return ids.mac("stream", &p, &c, &s), nil
}

// EventIDInput mirrors EventIdInput in events.ts. Optional strings are pointers
// so an explicitly empty (invalid) value is distinct from an absent value.
type EventIDInput struct {
	Type      string
	Receipt   string
	Platform  *string
	ChannelID *string
	StreamID  *string
}

// EventID returns a stable 32-hex event ID bound to type, platform, channel,
// stream and receipt.
func (ids *GrowthIDs) EventID(input EventIDInput) (string, error) {
	if !containsString(eventTypes, input.Type) {
		return "", validationFail("type", "unknown event type")
	}
	if input.StreamID != nil && input.ChannelID == nil {
		return "", validationFail("channelId", "required with streamId")
	}
	if input.ChannelID != nil && input.Platform == nil {
		return "", validationFail("platform", "required with channelId")
	}
	var platformPart *string
	if input.Platform != nil {
		p, err := growthPlatformOf("platform", *input.Platform)
		if err != nil {
			return "", err
		}
		platformPart = &p
	}
	var channelPart *string
	if input.ChannelID != nil {
		c, err := growthRawID("channelId", *input.ChannelID)
		if err != nil {
			return "", err
		}
		channelPart = &c
	}
	var streamPart *string
	if input.StreamID != nil {
		s, err := growthRawID("streamId", *input.StreamID)
		if err != nil {
			return "", err
		}
		streamPart = &s
	}
	receipt, err := growthRawID("receipt", input.Receipt)
	if err != nil {
		return "", err
	}
	full := ids.mac("event", strPtr(input.Type), platformPart, channelPart, streamPart, &receipt)
	return full[:32], nil
}

// EventIDStrings is a convenience wrapper where an empty optional value means
// absent.
func (ids *GrowthIDs) EventIDStrings(eventType, receipt, platform, channelID, streamID string) (string, error) {
	input := EventIDInput{Type: eventType, Receipt: receipt}
	if platform != "" {
		input.Platform = &platform
	}
	if channelID != "" {
		input.ChannelID = &channelID
	}
	if streamID != "" {
		input.StreamID = &streamID
	}
	return ids.EventID(input)
}

// StreamEndedEventID returns the one stable ID for a stream closure.
func (ids *GrowthIDs) StreamEndedEventID(platform, channelID, streamID string) (string, error) {
	receipt := "stream_ended"
	return ids.EventID(EventIDInput{
		Type:      "stream_ended",
		Receipt:   receipt,
		Platform:  &platform,
		ChannelID: &channelID,
		StreamID:  &streamID,
	})
}
