package memory

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type stream struct {
	session                                            bson.M
	channelID, channelName, tier, customerID, language string
	snapshots, existing, archived                      []bson.D
	chat                                               []chatMessage
	chatCount                                          int
}

var (
	errNoSession           = errors.New("No closed stream session found")
	errAbsentClosedSession = fmt.Errorf("%w", errNoSession)
)

func (c *Client) resolveSession(ctx context.Context, in Input) (bson.M, error) {
	sessionID := doc.TrimSpace(in.SessionID)
	streamID := doc.TrimSpace(in.StreamID)
	if sessionID != "" {
		id, err := bson.ObjectIDFromHex(sessionID)
		if err != nil {
			return nil, err
		}
		row, err := c.repo.one(ctx, sessions, bson.M{"channelID": in.ChannelID, "_id": id}, nil)
		if row != nil || err != nil {
			return row, err
		}
	}
	filter := bson.M{"channelID": in.ChannelID, "ended_at": bson.M{"$ne": nil}}
	order := bson.D{{Key: "ended_at", Value: -1}}
	if streamID != "" {
		filter["stream_id"] = streamID
		row, err := c.repo.one(ctx, sessions, filter, order)
		if row != nil || err != nil {
			return row, err
		}
		delete(filter, "stream_id")
	}
	return c.repo.one(ctx, sessions, filter, order)
}

func tierLimits(tier string) (fetch, sample, examples int) {
	switch strings.ToLower(tier) {
	case "premium":
		return 500, 180, 5
	case "pro":
		return 1000, 720, 7
	default:
		return 250, 90, 3
	}
}

func (c *Client) setting(name string, def, minValue int) int {
	n, err := strconv.Atoi(c.env.Vars.Get(name))
	if err != nil {
		return def
	}
	return max(minValue, n)
}

func (c *Client) build(ctx context.Context, in Input, s *stream) error {
	row, err := c.resolveSession(ctx, in)
	if err != nil {
		return err
	}
	if row == nil {
		return errAbsentClosedSession
	}
	started, ended := doc.Time(row, "started_at"), doc.Time(row, "ended_at")
	if ended.IsZero() {
		return errNoSession
	}
	if _, ok := row["_id"].(bson.ObjectID); !ok || started.IsZero() {
		return errors.New("invalid session")
	}
	if doc.Float(row, "duration_minutes") <= 0 {
		row["duration_minutes"] = doc.NumberValue(max(0, math.Round(ended.Sub(started).Minutes())))
	}
	s.session = row
	fetch, sample, examples := tierLimits(s.tier)
	rows, err := c.repo.many(ctx, snapshots, bson.M{"channelID": in.ChannelID, "session_id": row["_id"]}, bson.D{{Key: "captured_at", Value: 1}}, 0)
	if err != nil {
		return err
	}
	s.snapshots = make([]bson.D, 0, len(rows))
	for _, r := range rows {
		s.snapshots = append(s.snapshots, bson.D{
			{Key: "capturedAt", Value: doc.ISOTime(doc.Time(r, "captured_at"))},
			{Key: "viewers", Value: doc.Float(r, "viewers")},
			{Key: "title", Value: doc.String(r, "title")},
			{Key: "gameName", Value: doc.String(r, "game_name")},
		})
	}
	for _, status := range []string{"confirmed", "archived"} {
		// The configured read cap is at least 25. Only the first 3/5/7 are ever used.
		limit := min(examples, c.setting("STREAM_MEMORY_EXISTING_MEMORY_LIMIT", 120, 25))
		rows, err := c.repo.many(ctx, memories, bson.M{"channelID": in.ChannelID, "status": status}, bson.D{{Key: "updatedAt", Value: -1}}, limit)
		if err != nil {
			return err
		}
		list := make([]bson.D, 0, len(rows))
		for _, r := range rows {
			m := bson.D{
				{Key: "memoryID", Value: r["_id"]},
				{Key: "status", Value: status},
				{Key: "type", Value: first(doc.String(r, "type"), "channel_lore")},
				{Key: "confidence", Value: doc.Float(r, "confidence")},
				{Key: "summary", Value: doc.String(r, "summary")},
				{Key: "content", Value: doc.String(r, "content")},
				{Key: "useCount", Value: doc.Float(r, "useCount")},
			}
			for _, k := range []string{"lastUsedAt", "updatedAt"} {
				if t := doc.Time(r, k); !t.IsZero() {
					m = append(m, bson.E{Key: k, Value: doc.ISOTime(t)})
				}
			}
			list = append(list, m)
		}
		if status == "confirmed" {
			s.existing = list
		} else {
			s.archived = list
		}
	}
	messages, err := chatWindow(ctx, c.vectors, in.ChannelID, started.Unix(), ended.Unix(), fetch)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.env.Log.Warn("Stream memory chat window unavailable", nil)
		messages = []chatMessage{}
	}
	s.chatCount = len(messages)
	s.chat = sampleChat(messages, sample)
	// detectLanguage returns full names ("english", "spanish", ...), none
	// of which pass the source's en/es check. The effective fallback is es.
	if s.language != "en" {
		s.language = "es"
	}
	return nil
}

func (s *stream) payload(source string, p bson.M) bson.D {
	var active bson.M
	for _, profile := range doc.Array(p, "profiles") {
		if active == nil {
			active = doc.Map(profile)
		}
		if doc.String(profile, "profileID") == doc.String(p, "activeProfileId") {
			active = doc.Map(profile)
			break
		}
	}
	persona := func(k, def string) string { return first(doc.String(active, k), doc.String(p, k), def) }
	r := s.session
	session := bson.D{
		{Key: "id", Value: r["_id"]},
		{Key: "streamID", Value: doc.String(r, "stream_id")},
		{Key: "channel", Value: doc.String(r, "channel")},
		{Key: "status", Value: first(doc.String(r, "status"), "offline")},
		{Key: "startedAt", Value: doc.ISOTime(doc.Time(r, "started_at"))}, {Key: "endedAt", Value: doc.ISOTime(doc.Time(r, "ended_at"))},
		{Key: "durationMinutes", Value: doc.Float(r, "duration_minutes")},
		{Key: "averageViewers", Value: doc.Float(r, "average_viewers")},
		{Key: "peakViewers", Value: doc.Float(r, "peak_viewers")},
		{Key: "follows", Value: doc.Float(r, "follows")},
		{Key: "subs", Value: doc.Float(r, "subs")},
		{Key: "bits", Value: doc.Float(r, "bits")},
		{Key: "donations", Value: doc.Float(r, "donations")},
	}
	return bson.D{
		{Key: "mode", Value: source}, {Key: "channelID", Value: s.channelID}, {Key: "session", Value: session},
		{Key: "persona", Value: bson.D{
			{Key: "mode", Value: persona("personaMode", "original")},
			{Key: "tonePreset", Value: persona("tonePreset", "balanced")},
			{Key: "personality", Value: persona("personality", "")},
		}},
		{Key: "sampledChatMessages", Value: s.chat},
		{Key: "snapshots", Value: s.snapshots},
		{Key: "existingMemories", Value: s.existing},
		{Key: "archivedMemories", Value: s.archived},
	}
}
