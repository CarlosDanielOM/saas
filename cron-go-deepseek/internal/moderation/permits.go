package moderation

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const permitUsage = "Usage: $(permit [user] [seconds]). No arguments permits everyone for 60s; a number permits everyone for that many seconds (1-600); a username permits only that user."

var (
	permitLoginPattern  = regexp.MustCompile(`(?i)^[a-z0-9_]{1,25}$`)
	permitNumberPattern = regexp.MustCompile(`^\d+$`)
)

// PermitTarget is one parsed permit argument result.
type PermitTarget struct {
	Login    string
	HasLogin bool
	Seconds  int64
}

// ParsePermitArgs parses permit command arguments.
func ParsePermitArgs(rawArgs []string) (PermitTarget, string) {
	args := make([]string, 0, len(rawArgs))
	for _, raw := range rawArgs {
		value := TrimJS(raw)
		if value != "" {
			args = append(args, value)
		}
	}
	if len(args) == 0 {
		return PermitTarget{Seconds: PermitDefaultSeconds}, ""
	}
	if len(args) > 2 {
		return PermitTarget{}, permitUsage
	}
	parseSeconds := func(raw string) (int64, bool) {
		if !permitNumberPattern.MatchString(raw) {
			return 0, false
		}
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			// The pattern accepted only digits, so the error is an overflow:
			// like parseInt followed by the range check, it is out of range.
			return 0, true
		}
		if parsed < PermitMinSeconds || parsed > PermitMaxSeconds {
			return 0, true
		}
		return parsed, true
	}
	first := args[0]
	if len(args) == 1 {
		if permitNumberPattern.MatchString(first) {
			seconds, inRange := parseSeconds(first)
			if !inRange {
				return PermitTarget{}, "Duration must be between 1 and 600 seconds."
			}
			if seconds == 0 {
				return PermitTarget{}, "Duration must be between 1 and 600 seconds."
			}
			return PermitTarget{Seconds: seconds}, ""
		}
		login := NormalizePermitLogin(first)
		if !permitLoginPattern.MatchString(login) {
			return PermitTarget{}, permitUsage
		}
		return PermitTarget{Login: login, HasLogin: true, Seconds: PermitDefaultSeconds}, ""
	}
	login := NormalizePermitLogin(first)
	if permitNumberPattern.MatchString(first) || !permitLoginPattern.MatchString(login) {
		return PermitTarget{}, permitUsage
	}
	if !permitNumberPattern.MatchString(args[1]) {
		return PermitTarget{}, "Duration must be a number between 1 and 600 seconds."
	}
	seconds, err := strconv.ParseInt(args[1], 10, 64)
	if err != nil || seconds < PermitMinSeconds || seconds > PermitMaxSeconds {
		return PermitTarget{}, "Duration must be a number between 1 and 600 seconds."
	}
	return PermitTarget{Login: login, HasLogin: true, Seconds: seconds}, ""
}

// NormalizePermitLogin normalizes a permit login.
func NormalizePermitLogin(raw string) string {
	value := TrimJS(raw)
	value = strings.TrimLeft(value, "@")
	return strings.ToLower(value)
}

// PermitUserKey is the per-user permit cache key.
func PermitUserKey(channelID, login string) string {
	return "moderation:" + channelID + ":permit:user:" + strings.ToLower(login)
}

// PermitChannelKey is the channel-wide permit cache key.
func PermitChannelKey(channelID string) string {
	return "moderation:" + channelID + ":permit:channel"
}

// GrantPermit sets a permit whose expiry is the bypass lifetime.
func GrantPermit(ctx context.Context, cache redis.UniversalClient, channelID string, seconds int64, login string, now time.Time) error {
	if cache == nil {
		return errors.New("moderation: cache client is not configured")
	}
	key := PermitChannelKey(channelID)
	if login != "" {
		key = PermitUserKey(channelID, login)
	}
	expiresAt := now.UnixMilli() + seconds*1000
	return cache.Set(ctx, key, strconv.FormatInt(expiresAt, 10), time.Duration(seconds)*time.Second).Err()
}

// HasActivePermit reports whether a user or channel permit exists.
func HasActivePermit(ctx context.Context, cache redis.UniversalClient, channelID, login string) (bool, error) {
	if cache == nil {
		return false, errors.New("moderation: cache client is not configured")
	}
	_, err := cache.Get(ctx, PermitUserKey(channelID, login)).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return false, err
	}
	userPresent := err == nil
	_, channelErr := cache.Get(ctx, PermitChannelKey(channelID)).Result()
	if channelErr != nil && !errors.Is(channelErr, redis.Nil) {
		return false, channelErr
	}
	return userPresent || channelErr == nil, nil
}
