package commandai

import (
	"cmp"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func failure(s string) bson.M   { return bson.M{"success": false, "error": s} }
func success(result any) bson.M { return bson.M{"success": true, "result": result} }

func (t *turn) tool(name string, args bson.M) bson.M {
	switch name {
	case "AST_PARSER":
		t.attempts++
		if t.attempts > 2 {
			return failure("AST command attempts exhausted for this turn. Do not retry the AST_PARSER tool again. Respond to the user normally and explain the action could not be completed.")
		}
		return t.command(args)
	case "ast_docs":
		return t.docs(args)
	case "search":
		return t.search(doc.String(args, "query"))
	case "chat_summary":
		return t.summary(args)
	case "stream_stats":
		return t.stats()
	case "recall_memory":
		return t.recall(args)
	case "create_memory":
		return t.create(args)
	}
	return failure("Tool or action unavailable for this request")
}

var astFailure = regexp.MustCompile(`(?i)usage:|\[parse error|\[loop error|^error\b|\berror |not found|invalid |is disabled|failed to|unauthorized|incorrect user authorization|does not have (valid |the )?permissions`)
var selfBan = regexp.MustCompile(`(?i)^\$?\(?ban\.self(?:\s|\))`)

func (t *turn) command(args bson.M) bson.M {
	cmd := doc.String(args, "command")
	if cmd == "" {
		return failure("Command is required and must be a string")
	}
	if t.id == "" {
		return failure("Channel ID is missing from context")
	}
	requested, ok := args["userlevel"].(float64)
	if !ok || requested < 1 || requested > 9 || math.IsNaN(requested) {
		return failure("Userlevel must be a number between 1 and 9")
	}
	actual := max(1, min(10, t.Level))
	ec := ast.NewExecutionContext()
	ec.BroadcasterID = t.id
	ec.UserLogin = cmp.Or(t.Username, "AI")
	ec.UserDisplayName = ec.UserLogin
	ec.UserLevel = min(actual, int(requested))
	ec.UserPlan = ast.ParsePlan(t.Account.PlanTier)
	ec.Streamer = &ast.Streamer{ID: t.id, Name: t.Account.Name, Plan: ec.UserPlan}
	ec.Authorization = &ast.Authorization{Origin: "llm", Identity: &ast.AuthorizationIdentity{Level: float64(actual), Tags: []string{}}}
	cmd = ast.Trim(cmd)
	program := cmd
	if !strings.HasPrefix(program, "$(") {
		program = "$(" + program + ")"
	}
	parsed := t.Engine.Parse(program)
	var text string
	if parsed.Error != "" {
		text = "[Parse error: " + parsed.Error + "]"
	} else {
		res, err := t.Engine.Evaluate(t.ctx, parsed.AST, ec)
		if err != nil {
			return failure("AST command failed")
		}
		refs := res.Context.Run.TakeReferences()
		if len(refs) > 0 {
			if t.Delivery == nil || t.Delivery.Execute == nil {
				return failure("Command delivery unavailable")
			}
			if _, err := t.Delivery.Deliver(t.ctx, t.id, &ast.DeliveryMessage{References: refs}, true); err != nil {
				return failure("Command delivery unavailable")
			}
		}
		text = ast.Text(res.Value)
	}
	if text == "" || text == "null" || text == "undefined" {
		return success("Command executed successfully")
	}
	if !astFailure.MatchString(text) {
		return success(text)
	}
	out := failure(text)
	if !strings.Contains(strings.ToLower(text), "permission denied") && !selfBan.MatchString(cmd) {
		if words := strings.Fields(cmd); len(words) > 0 {
			if docs := lookup(words[0]); docs != nil {
				out["docs"] = docs
				out["retryHint"] = "Command failed. Documentation for the attempted command is attached in docs. You may retry exactly once with the corrected syntax; if it fails again, respond normally."
			}
		}
	}
	return out
}

func (t *turn) search(query string) bson.M {
	if doc.TrimSpace(query) == "" {
		return failure("Search query is required")
	}
	endpoint := "https://search.myhomelab.wtf/search?" + url.Values{"q": {query}, "format": {"json"}}.Encode()
	data, _ := t.request("GET", endpoint, http.Header{}, nil, 30*time.Second, 0)
	if data == nil {
		return failure("Unknown search error")
	}
	if doc.Truthy(data["error"]) {
		return failure("Search failed: " + ast.JSString(data["error"]))
	}
	results := []bson.M{}
	for _, v := range doc.Array(data, "results") {
		results = append(results, bson.M{"title": cmp.Or(doc.String(v, "title"), "Untitled"), "url": doc.String(v, "url"), "content": doc.String(v, "content"), "score": doc.Float(v, "score")})
		if len(results) == 3 {
			break
		}
	}
	return bson.M{"success": true, "results": results}
}

func (t *turn) tier(free, premium, pro int) int {
	switch t.Account.PlanTier {
	case "premium":
		return premium
	case "pro":
		return pro
	}
	return free
}
func (t *turn) summary(args bson.M) bson.M {
	limit := t.tier(20, 30, 50)
	if n := doc.Number(args, "count"); n != 0 && !math.IsNaN(n) {
		limit = max(1, int(min(n, float64(limit))))
	}
	rows, _ := t.cache.LRange(t.ctx, "twitch:"+t.id+":chat:history", 0, int64(limit-1)).Result()
	items := []bson.M{}
	for _, raw := range rows {
		var m bson.M
		if json.Unmarshal([]byte(raw), &m) != nil {
			items = items[:0]
			break
		}
		if msg := doc.String(m, "message"); msg != "" {
			items = append(items, bson.M{"username": cmp.Or(doc.String(m, "username"), "unknown"), "message": msg, "timestamp": doc.Number(m, "timestamp")})
		}
	}
	return success(bson.M{"messages": items, "messageCount": len(items)})
}

func (t *turn) stream() bson.M {
	raw, err := t.cache.Get(t.ctx, "site:analytics:live:channels").Bytes()
	var rows []bson.M
	if err == nil && json.Unmarshal(raw, &rows) == nil {
		maxAge := max(30000, activity.EnvNumber(t.Env.Vars.Get("SITE_ANALYTICS_LIVE_CHANNELS_STALE_AFTER_MS"), 60000))
		for i := len(rows) - 1; i >= 0; i-- {
			row := rows[i]
			fetched := doc.Time(row, "fetchedAt")
			if ast.JSString(row["channelID"]) != t.id || fetched.UnixMilli() <= 0 || float64(t.Env.Clock.Now().UnixMilli()-fetched.UnixMilli()) > maxAge {
				continue
			}
			state := bson.M{"isLive": true, "viewerCount": doc.Number(row, "viewers")}
			for _, k := range []string{"title", "gameName"} {
				if doc.Truthy(row[k]) {
					state[k] = row[k]
				}
			}
			if ts := doc.Time(row, "startedAt"); !ts.IsZero() {
				state["startedAt"] = doc.ISOTime(ts)
				state["uptimeMinutes"] = max(0, math.Round(t.Env.Clock.Now().Sub(ts).Minutes()))
			}
			return state
		}
	}
	return bson.M{"isLive": false}
}

func (t *turn) stats() bson.M {
	db, err := t.Env.Mongo.Database(t.ctx, "stream_stats")
	var row bson.M
	if err != nil || db.Collection("streamsessions").FindOne(t.ctx, bson.M{"channelID": t.id, "status": "live", "ended_at": nil}).Decode(&row) != nil {
		return success(bson.M{"isLive": false, "note": "The stream is currently offline or no session data is available."})
	}
	started := doc.Time(row, "started_at")
	board := t.stream()
	current := doc.Float(board, "viewerCount")
	if board["isLive"] != true {
		var snapshot bson.M
		_ = db.Collection("streamviewersnapshots").FindOne(t.ctx, bson.M{"channelID": t.id, "session_id": row["_id"]}, options.FindOne().SetSort(bson.D{{Key: "captured_at", Value: -1}})).Decode(&snapshot)
		current = doc.Float(snapshot, "viewers")
	}
	data := bson.M{"isLive": true, "startedAt": doc.ISOTime(started), "durationMinutes": math.Round(t.Env.Clock.Now().Sub(started).Minutes()), "averageViewers": doc.Float(row, "average_viewers"), "peakViewers": doc.Float(row, "peak_viewers"), "currentViewers": max(0, current)}
	for _, k := range []string{"follows", "subs", "bits", "donations", "messages", "commands"} {
		data[k] = doc.Float(row, k)
	}
	return success(data)
}
