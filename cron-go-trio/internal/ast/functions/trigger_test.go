package functions

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type triggerTestProvider struct {
	t                 *testing.T
	token             twitch.Secret
	account           *twitch.Account
	tokenCalls, posts int
	status            int
	response          string
	payload           bson.M
	receipts          []string
}

func (p *triggerTestProvider) AccessToken(_ context.Context, id string, rejected twitch.Secret) (twitch.Secret, error) {
	p.tokenCalls++
	if id != "channel" || !rejected.IsZero() {
		p.t.Fatal("wrong trigger token owner or retry")
	}
	if p.token.IsZero() {
		return "", twitch.ErrTokenUnavailable
	}
	return p.token, nil
}
func (p *triggerTestProvider) Account(_ context.Context, id string) (*twitch.Account, error) {
	if id != "channel" {
		p.t.Fatal(id)
	}
	return p.account, nil
}
func (p *triggerTestProvider) Do(req *http.Request) (*http.Response, error) {
	p.posts++
	defer req.Body.Close()
	if req.URL.String() != "https://api.domdimabot.com/triggers/channel/send" || req.Method != "POST" || req.Header.Get("Authorization") != "Bearer fixture" || req.Header.Get("Content-Type") != "application/json" {
		p.t.Fatal("incorrect trigger request")
	}
	p.payload = nil
	if err := json.NewDecoder(req.Body).Decode(&p.payload); err != nil {
		p.t.Fatal(err)
	}
	if p.status == 0 {
		return nil, errors.New("response lost")
	}
	return &http.Response{StatusCode: p.status, Body: io.NopCloser(strings.NewReader(p.response))}, nil
}
func (p *triggerTestProvider) RecordTriggerSent(channel, source string) {
	p.receipts = append(p.receipts, channel+"/"+source)
}

func TestTriggerPlaybackEligibilityAndPayload(t *testing.T) {
	id, itemID, assetID, ownID := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	const name = "笛 🎺"
	row := bson.M{"_id": id, "channelID": "channel", "name": name, "libraryItemID": itemID, "assetID": ownID, "volume": 0, "isEnabled": true, "file": "horn.mp3"}
	item := bson.M{"_id": itemID, "channelID": "channel", "assetID": assetID, "isActive": true, "deletedAt": nil}
	asset := bson.M{"_id": assetID, "mimeType": "video/mp4", "deletedAt": nil}
	own := bson.M{"_id": ownID, "mimeType": "audio/mpeg", "deletedAt": nil}
	tables := map[string][]bson.M{"triggers": {row}, "usermedialibraryitems": {item}, "mediaassets": {asset, own}}
	find := func(table string, filter bson.M) (bson.M, error) {
		if table == "triggers" && filter["channelID"] != "channel" {
			t.Fatal("unscoped trigger query")
		}
		for _, record := range tables[table] {
			match := true
			for key, want := range filter {
				if record[key] != want {
					match = false
					break
				}
			}
			if match {
				return record, nil
			}
		}
		return nil, nil
	}
	p := &triggerTestProvider{t: t, token: "fixture", status: 202}
	d := Deps{Env: &core.Env{HTTP: p, Vars: core.MapVars{"SECRET_KEY": "fixture-key"}}, Growth: p}
	ec := ast.NewExecutionContext()
	ec.BroadcasterID = "channel"
	ec.UserID, ec.UserLogin, ec.UserDisplayName = "42", "viewer", "Áda 🎵"
	ec.EventData = map[string]any{"message_id": "m-1", "id": "r-1", "redeemed_at": "date"}
	c := &ast.Call{Ctx: t.Context(), Exec: ec}
	play := func(target string, queue bool, want string) {
		t.Helper()
		got, err := triggerPlay(c, d, target, queue, find, p)
		if err != nil || got != want {
			t.Fatalf("got %q, %v; want %q", got, err, want)
		}
	}
	target, queue := triggerArgs([]any{"  笛", "\ufeff", "🎺 ", "TrUE", " "})
	if target != name || !queue {
		t.Fatal(target, queue)
	}
	play(target, queue, "")
	body := p.payload
	link := doc.String(body, "url")
	if doc.String(body, "triggerId") != id.Hex() || body["name"] != name || body["mediaType"] != "video/mp4" || body["volume"] != float64(0) || body["queue"] != true ||
		doc.String(body, "firedBy.id") != "42" || doc.String(body, "firedBy.login") != "viewer" || doc.String(body, "firedBy.name") != "Áda 🎵" ||
		!strings.HasPrefix(link, triggerAPI+"/media/"+assetID.Hex()+"?k=") || len(strings.Split(link, "?k=")[1]) != 22 {
		t.Fatal(body)
	}
	if !reflect.DeepEqual(p.receipts, []string{"channel/chat:m-1"}) {
		t.Fatal(p.receipts)
	}
	// A second accepted action from one run uses the same growth source.
	ec.ScopeType = "timer"
	delete(row, "volume")
	delete(row, "isEnabled")
	item["channelID"] = "foreign"
	play(name, false, "")
	if _, ok := p.payload["firedBy"]; ok || p.payload["volume"] != float64(100) || p.payload["mediaType"] != "audio/mpeg" || p.payload["queue"] != false || p.receipts[1] != p.receipts[0] {
		t.Fatal(p.payload, p.receipts)
	}
	item["channelID"] = "channel"
	item["isActive"] = false
	ec.ScopeType = "command"
	ec.UserDisplayName = "\ufeff"
	delete(ec.EventData, "message_id")
	play(name, false, "")
	if p.payload["mediaType"] != "audio/mpeg" || doc.Get(p.payload, "firedBy.name") != nil || p.receipts[2] != "channel/redemption:r-1" {
		t.Fatal(p.payload, p.receipts)
	}
	item["isActive"] = true
	asset["deletedAt"] = true
	play(name, false, "")
	if p.payload["mediaType"] != "audio/mpeg" {
		t.Fatal(p.payload)
	}
	own["deletedAt"] = true
	play(name, false, "Trigger file not found: horn.mp3")
	row["isEnabled"] = false
	play(name, false, "Trigger is disabled: "+name)
	play("unknown", false, "Trigger not found: unknown")
	if p.posts != 4 || p.tokenCalls != 4 || len(p.receipts) != 4 {
		t.Fatal("ineligible playback reached provider")
	}
	row["isEnabled"] = true
	own["deletedAt"] = nil
	p.status, p.response = 409, `{"message":"No trigger overlay clients connected"}`
	play(name, false, "No trigger overlay clients connected")
	if p.posts != 5 || len(p.receipts) != 4 {
		t.Fatal("refusal recorded as a send or retried")
	}
}

func TestTriggerTokenRecoveryAndSingleAttempt(t *testing.T) {
	p := &triggerTestProvider{t: t}
	send := func(want string, posts int) {
		t.Helper()
		got := triggerSend(t.Context(), p, p, "channel", bson.M{"name": "♪"})
		if got != want || p.posts != posts {
			t.Fatal(got, p.posts)
		}
	}
	send("I don't have the permissions to perform this action. Please reauthenticate in the dashboard.", 0)
	p.account = &twitch.Account{HasPermissions: true}
	send("Failed to renew permissions. Please try again later.", 0)
	p.token = "fixture"
	p.status = 204
	send("", 1)
	p.status = 0
	send("Internal server error", 2)
	p.status, p.response = 401, "{}"
	send("Error sending trigger", 3)
	p.status, p.response = 500, "not JSON"
	send("Internal server error", 4)
	if p.tokenCalls != 6 {
		t.Fatal("unexpected auth retry")
	}
}

func TestTriggerUsageAndStorageFailure(t *testing.T) {
	r := ast.NewRegistry()
	if err := registerTrigger(r, Deps{}); err != nil {
		t.Fatal(err)
	}
	entry, _ := r.Lookup("trigger.send")
	for _, args := range [][]any{nil, {" "}, {" true ", " "}, {false}} {
		if result, err := entry.Handler(&ast.Call{Args: args}); err != nil || result != "Usage: $(trigger.send trigger_name true|false)" {
			t.Fatal(result, err)
		}
	}
	if name, q := triggerArgs([]any{"A", "true", "B", "false"}); name != "A true B" || q {
		t.Fatal(name, q)
	}
	errDB := errors.New("storage unavailable")
	_, err := triggerPlay(&ast.Call{Exec: ast.NewExecutionContext()}, Deps{}, "test", false, func(string, bson.M) (bson.M, error) { return nil, errDB }, nil)
	if !errors.Is(err, errDB) {
		t.Fatal(err)
	}
	if got := triggerPlaybackURL("abc", ""); got != "https://api.domdimabot.com/media/abc" {
		t.Fatal(got)
	}
}
