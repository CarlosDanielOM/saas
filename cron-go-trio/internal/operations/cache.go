package operations

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

func matching(ctx context.Context, c *redis.Client, pattern string) ([]string, error) {
	var cursor uint64
	var all []string
	for {
		keys, next, err := c.Scan(ctx, cursor, pattern, 256).Result()
		if err != nil {
			return nil, err
		}
		all = append(all, keys...)
		if next == 0 {
			return all, nil
		}
		cursor = next
	}
}

func clearMatches(ctx context.Context, c *redis.Client, patterns ...string) error {
	var keys []string
	for _, pattern := range patterns {
		matches, err := matching(ctx, c, pattern)
		if err != nil {
			return err
		}
		keys = append(keys, matches...)
	}
	for group := range slices.Chunk(keys, 256) {
		if err := c.Del(ctx, group...).Err(); err != nil {
			return err
		}
	}
	return nil
}

func (s *service) rows(ctx context.Context, name string, filter bson.M) ([]bson.D, error) {
	cur, err := s.db.Collection(name).Find(ctx, filter)
	if err != nil {
		return nil, err
	}
	var rows []bson.D
	err = cur.All(ctx, &rows)
	return rows, err
}

func (s *service) timers(ctx context.Context, c *redis.Client, id string, online bool) error {
	prefix := "timer:channel:" + id + ":"
	key := prefix + "timers"
	var timers []bson.D
	var err error
	if online {
		timers, err = s.rows(ctx, "custom_timers", bson.M{"channelID": id, "active": true})
	} else {
		err = c.SRem(ctx, "timer:active", id).Err()
	}
	if err != nil {
		return err
	}
	if len(timers) == 0 {
		ids, err := c.HKeys(ctx, key).Result()
		if err != nil {
			return err
		}
		for _, tid := range ids {
			if err = c.Del(ctx, prefix+"heartbeat:"+tid, prefix+"heartbeat-unit:"+tid).Err(); err != nil {
				return err
			}
		}
		if err = c.Del(ctx, key).Err(); err != nil {
			return err
		}
		if !online {
			return nil
		}
	} else {
		values := make(map[string]string, len(timers))
		for _, timer := range timers {
			oid, ok := doc.Get(timer, "_id").(bson.ObjectID)
			if !ok {
				return errors.New("invalid custom timer id")
			}
			raw, err := doc.MarshalString(timer)
			if err != nil {
				return err
			}
			values[oid.Hex()] = raw
		}
		if err = c.HSet(ctx, key, values).Err(); err != nil {
			return err
		}
		for tid := range values {
			tick, unit := prefix+"heartbeat:"+tid, prefix+"heartbeat-unit:"+tid
			n, err := c.Exists(ctx, tick, unit).Result()
			if err != nil {
				return err
			}
			if n != 2 {
				if err = c.MSet(ctx, tick, "0", unit, "minutes").Err(); err != nil {
					return err
				}
			}
		}
	}
	return c.SAdd(ctx, "timer:active", id).Err()
}

func (s *service) admins(ctx context.Context, c *redis.Client, id string) error {
	rows, err := s.rows(ctx, "admins", bson.M{"channelID": id, "actived": true})
	if err != nil {
		return err
	}
	key := "twitch:" + id + ":admins"
	if err := clearMatches(ctx, c, key+"*", id+":admins*"); err != nil {
		return err
	}
	lower := cases.Lower(language.Und)
	for _, admin := range rows {
		uid, name := doc.String(admin, "adminID"), lower.String(doc.String(admin, "adminName"))
		if uid == "" || name == "" {
			continue
		}
		perms := doc.Array(admin, "permissions")
		if perms == nil {
			perms = []any{}
		}
		raw, err := doc.MarshalString(perms)
		if err != nil {
			return err
		}
		if doc.Bool(admin, "actived") && (slices.Contains(perms, any("*")) || slices.Contains(perms, any("chat:admin"))) {
			if err = c.SAdd(ctx, key, name).Err(); err != nil {
				return err
			}
			if err = c.SAdd(ctx, key+":ids", uid).Err(); err != nil {
				return err
			}
		}
		if err = c.HSet(ctx, key+":"+uid, "adminID", uid, "adminName", name, "channelID", id, "channelName", doc.String(admin, "channelName"), "permissions", raw, "actived", "true").Err(); err != nil {
			return err
		}
	}
	s.env.Log.Info(fmt.Sprintf("Loaded %d admins into cache for channel %s", len(rows), id), nil)
	return nil
}

type editor struct {
	ID   string  `json:"user_id"`
	Name *string `json:"user_name"`
}

func readEditors(res *twitch.Response) ([]editor, error) {
	var data struct {
		Data  []editor
		Error any
	}
	if res.Decode(&data) != nil {
		return nil, errors.New("Reconciling channel editors failed: Internal server error")
	}
	if !res.OK() || doc.Truthy(data.Error) {
		msg := fmt.Sprintf("Reconciling channel editors failed: Twitch editor lookup failed (%d)", res.Status)
		if res.Status == 401 || res.Status == 403 {
			return nil, fmt.Errorf("%s: %w", msg, errAuth)
		}
		return nil, errors.New(msg)
	}
	if data.Data == nil {
		return nil, errors.New("Invalid Twitch editor list")
	}
	for _, entry := range data.Data {
		if entry.Name == nil {
			return nil, errors.New("Invalid Twitch editor name")
		}
	}
	return data.Data, nil
}

func (s *service) editors(ctx context.Context, id string) error {
	c, err := s.env.Redis.Client(ctx, "getChannelEditors")
	if err != nil {
		return err
	}
	res, err := s.tw.HelixStreamer(ctx, id, twitch.Request{Path: "channels/editors", Operation: "get_channel_editors", Query: map[string][]string{"broadcaster_id": {id}}, Timeout: 10 * time.Second})
	if err != nil {
		if errors.Is(err, twitch.ErrRefreshUnavailable) {
			return errors.New("Reconciling channel editors failed: Unable to refresh Twitch streamer token")
		}
		return errors.New("Reconciling channel editors failed: Twitch editor lookup unavailable")
	}
	editors, err := readEditors(res)
	if err != nil {
		return err
	}
	key := "twitch:" + id + ":editors"
	lower := cases.Lower(language.Und)
	_, err = c.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.Del(ctx, key, key+":ids", id+":channel:editors")
		for _, entry := range editors {
			if login := lower.String(*entry.Name); login != "" {
				pipe.SAdd(ctx, key, login)
			}
			if entry.ID != "" {
				pipe.SAdd(ctx, key+":ids", entry.ID)
			}
		}
		pipe.Expire(ctx, key, 24*time.Hour)
		pipe.Expire(ctx, key+":ids", 24*time.Hour)
		return nil
	})
	return err
}
