package functions

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func channelChoices(kind string) string {
	if kind == "poll" {
		return "choices"
	}
	return "outcomes"
}

func channelStart(id, kind, raw string) (bson.M, string) {
	usage := "$(start." + kind + " \"title;option1/option2;seconds\") — the whole argument must be wrapped in double quotes because ; is reserved syntax"
	if raw == "" {
		return nil, "Usage: " + usage
	}
	parts := strings.Split(raw, ";")
	for i, v := range parts {
		parts[i] = ast.Trim(v)
	}
	invalid := "Invalid " + kind + " format. Use: " + usage
	if len(parts) < 3 || parts[0] == "" || kind == "poll" && len(parts) > 4 {
		return nil, invalid
	}
	var choices []bson.M
	for _, s := range strings.Split(parts[1], "/") {
		if title := ast.Trim(s); title != "" {
			choices = append(choices, bson.M{"title": title})
		}
	}
	duration := ast.StringToNumber(parts[2])
	if len(choices) < 2 || math.IsNaN(duration) || duration <= 0 {
		return nil, invalid
	}
	body := bson.M{"broadcaster_id": id, "title": parts[0], channelChoices(kind): choices}
	field := "prediction_window"
	if kind == "poll" {
		field = "duration"
		if len(parts) == 4 {
			points, err := strconv.Atoi(parts[3])
			if err != nil || !channelDigits.MatchString(parts[3]) || points > 1000000 {
				return nil, "Channel Points per vote must be a whole number from 0 to 1000000. Use 0 or omit the fourth part to disable extra votes."
			}
			if points > 0 {
				body["channel_points_voting_enabled"] = true
				body["channel_points_per_vote"] = points
			}
		}
	}
	if math.IsInf(duration, 1) {
		body[field] = nil
	} else {
		body[field] = duration
	}
	return body, ""
}

func channelCurrent(c *ast.Call, d Deps, kind string) (bson.M, string, bool) {
	result := twitchRequest(c, d, twitch.RoleStreamer, "GET", kind+"s", url.Values{"broadcaster_id": {c.Exec.BroadcasterID}}, nil)
	if result.problem != "" {
		return nil, result.problem, result.status == 404
	}
	if result.data == nil {
		return nil, twitchInternal, false
	}
	if len(result.data) == 0 {
		if kind == "poll" {
			return nil, "Poll not found", true
		}
		return nil, "Prediction not found", true
	}
	current := result.first()
	for _, v := range result.data {
		if status := doc.String(v, "status"); status == "ACTIVE" || kind == "prediction" && status == "LOCKED" {
			current = doc.Map(v)
			break
		}
	}
	if doc.Array(current, channelChoices(kind)) == nil {
		return nil, twitchInternal, false
	}
	return current, "", false
}

var channelNumeric = regexp.MustCompile("^[0-9.]+$")
var channelIndex = regexp.MustCompile("^[1-9][0-9]*$")

func channelWinner(rows []any, raw string) (string, string) {
	if channelIndex.MatchString(raw) {
		i, err := strconv.Atoi(raw)
		if err == nil && i <= len(rows) {
			if id := doc.String(rows[i-1], "id"); id != "" {
				return id, ""
			}
		}
		return "", fmt.Sprintf("option number must be between 1 and %d.", len(rows))
	}
	var matches []string
	for _, o := range rows {
		if ast.Lower(doc.Trimmed(o, "title")) == ast.Lower(raw) {
			matches = append(matches, doc.String(o, "id"))
		}
	}
	if len(matches) > 1 {
		return "", "ambiguous option title; use the option number shown by get.prediction."
	}
	if len(matches) == 0 || matches[0] == "" {
		return "", "use an exact option title shown by get.prediction."
	}
	return matches[0], ""
}

func channelDescribe(kind string, row bson.M) string {
	items := doc.Array(row, channelChoices(kind))
	if len(items) == 0 {
		return "Error getting " + kind + ": Twitch returned no " + channelChoices(kind) + "."
	}
	var labels []string
	for i, v := range items {
		line := fmt.Sprintf("%d: %s", i+1, doc.String(v, "title"))
		if kind == "poll" {
			line += " (" + doc.FormatNumber(doc.Float(v, "votes")) + " votes)"
		}
		labels = append(labels, line)
	}
	title, status := doc.String(row, "title"), doc.String(row, "status")
	if kind == "poll" {
		return "Question: " + title + " | Status: " + status + " | Choices: " + strings.Join(labels, " | ")
	}
	return "Question: " + title + "\nStatus: " + status + "\nOptions:\n" + strings.Join(labels, "\n")
}

func channelInteraction(c *ast.Call, d Deps, raw string) string {
	action, kind, _ := strings.Cut(c.Name, ".")
	prefix := "Error " + map[string]string{"start": "starting", "get": "getting", "end": "ending", "lock": "locking", "cancel": "cancelling"}[action] + " " + kind + ": "
	id := c.Exec.BroadcasterID
	if action == "start" {
		body, problem := channelStart(id, kind, raw)
		if problem != "" {
			return problem
		}
		return channelChange(c, d, kind, prefix, "POST", body)
	}
	if c.Name == "end.prediction" {
		if raw == "" {
			return "Usage: $(end.prediction \"exact option title\") or $(end.prediction option_number)"
		}
		if channelNumeric.MatchString(raw) && !channelIndex.MatchString(raw) {
			return prefix + "provide a valid option number."
		}
	}
	current, problem, _ := channelCurrent(c, d, kind)
	if problem != "" {
		return prefix + problem
	}
	key, status := doc.String(current, "id"), doc.String(current, "status")
	if c.Name == "get.poll" {
		if key == "" {
			return prefix + "there is no poll."
		}
		return channelDescribe(kind, current)
	}
	if key == "" || status != "ACTIVE" && !(kind == "prediction" && status == "LOCKED") {
		return prefix + "there is no active " + kind + "."
	}
	body := bson.M{"broadcaster_id": id, "id": key}
	switch c.Name {
	case "get.prediction":
		return channelDescribe(kind, current)
	case "end.prediction":
		winner, problem := channelWinner(doc.Array(current, "outcomes"), raw)
		if problem != "" {
			return prefix + problem
		}
		body["status"] = "RESOLVED"
		body["winning_outcome_id"] = winner
	case "lock.prediction":
		if status == "LOCKED" {
			return ""
		}
		body["status"] = "LOCKED"
	case "cancel.prediction":
		body["status"] = "CANCELED"
	case "end.poll":
		body["status"] = "ARCHIVED"
	case "cancel.poll":
		body["status"] = "TERMINATED"
	}
	return channelChange(c, d, kind, prefix, "PATCH", body)
}

func channelChange(c *ast.Call, d Deps, kind, prefix, method string, body bson.M) string {
	var undo func()
	if body["status"] == "TERMINATED" {
		undo = channelMarkCanceled(c, d, doc.String(body, "id"))
	}
	res := twitchRequest(c, d, twitch.RoleStreamer, method, kind+"s", nil, body)
	if res.problem != "" {
		if undo != nil && res.status >= 400 && res.status < 500 {
			undo()
		}
		return prefix + res.problem
	}
	if doc.Array(res.first(), channelChoices(kind)) == nil {
		return prefix + twitchInternal
	}
	interactionForget(c, d, kind)
	return ""
}

// EventSub may arrive before PATCH returns. Claim first, and undo only our
// own claim on a definite refusal. Network failures may have committed.
func channelMarkCanceled(c *ast.Call, d Deps, poll string) func() {
	id := c.Exec.BroadcasterID
	key := "twitch:" + id + ":poll:canceled:" + poll
	client, _ := cache(c, d)
	if client != nil {
		client.Set(c.Ctx, key, "1", 7*24*time.Hour)
	}
	db, err := database(c, d)
	claim := id + ":poll:" + poll
	if err == nil {
		_, err = db.Collection("interaction_dispositions").InsertOne(c.Ctx, bson.M{"_id": claim, "channelID": id, "kind": "poll", "disposition": "canceled", "at": d.Env.Clock.Now()})
	}
	return func() {
		if client != nil {
			client.Del(c.Ctx, key)
		}
		interactionForget(c, d, "poll")
		if err == nil {
			db.Collection("interaction_dispositions").DeleteOne(c.Ctx, bson.M{"_id": claim, "disposition": "canceled"})
		}
	}
}
