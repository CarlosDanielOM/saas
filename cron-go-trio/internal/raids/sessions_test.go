package raids

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func TestHistoryReplayAfterInterruptedSchedule(t *testing.T) {
	now := time.UnixMilli(1800000000000)
	raw := M{"from_broadcaster_user_id": "in", "from_broadcaster_user_login": "🌎", "from_broadcaster_user_name": strings.Repeat("雪🦊", 33), "to_broadcaster_user_id": "out", "viewers": "-5"}
	event := domain.Event{ChannelID: "42", EventKey: "raid:🌎", Source: "twitch-eventsub", Type: "channel.raid.received", OccurredAt: now, ExpiresAt: now.Add(day), Payload: M{"event": raw}}
	id, row, err := historyRow(event, now)
	expected := sha256.Sum256([]byte("42:raid:🌎"))
	if err != nil || id != hex.EncodeToString(expected[:]) || row["peerID"] != "in" || row["peerName"] != strings.Repeat("雪🦊", 32) || row["viewers"] != int32(0) {
		t.Fatal(id, row, err)
	}
	persisted := map[string]M{}
	scheduled := 0
	lost := errors.New("schedule interrupted")
	save := func() error {
		if _, ok := persisted[id]; ok {
			return mongo.CommandError{Code: 11000}
		}
		persisted[id] = row
		return nil
	}
	schedule := func() error {
		scheduled++
		if scheduled == 1 {
			return lost
		}
		return nil
	}
	if err = persistHistory(save, schedule); !errors.Is(err, lost) {
		t.Fatal(err)
	}
	raw["viewers"] = 99
	replay, updated, err := historyRow(event, now.Add(time.Second))
	if err != nil || replay != id || updated["viewers"] != int32(99) {
		t.Fatal(updated, err)
	}
	row = updated
	if err = persistHistory(save, schedule); err != nil || scheduled != 2 || len(persisted) != 1 || persisted[id]["viewers"] != int32(0) {
		t.Fatal("failed replay", err)
	}
	if err = persistHistory(func() error { return lost }, schedule); err != lost || scheduled != 2 {
		t.Fatal("scheduled after failed save")
	}
	event.Type = "channel.raid.sent"
	_, row, err = historyRow(event, now)
	if err != nil || row["direction"] != "outgoing" || row["peerID"] != "out" {
		t.Fatal(row, err)
	}
	for _, bad := range []any{math.NaN(), math.Inf(1), "invalid"} {
		raw["viewers"] = bad
		if _, _, err = historyRow(event, now); err == nil {
			t.Fatal(bad)
		}
	}
	delete(raw, "viewers")
	if _, _, err = historyRow(event, now); err == nil {
		t.Fatal("missing viewer count")
	}
	if err = History(t.Context(), &core.Env{Clock: &fixtureClock{now: event.ExpiresAt}}, event); err != nil {
		t.Fatal(err)
	}
}

func TestSessionBoundariesAndAdmission(t *testing.T) {
	at := time.UnixMilli(1800000000000).UTC()
	session := M{"captureUntil": dateValue(at)}
	if !captures(session, at) || captures(session, at.Add(time.Millisecond)) {
		t.Fatal("captureUntil is inclusive")
	}
	session["endedAt"] = dateValue(at)
	if captures(session, at) || !captures(session, at.Add(-time.Millisecond)) {
		t.Fatal("endedAt is exclusive")
	}
	repair := reassign("new", at)
	if repair["purgeAt"] != at.Add(73*time.Hour) || !reflect.DeepEqual(repair["eligibleRequestIDs"], A{}) || !reflect.DeepEqual(repair["queuedRequestIDs"], A{}) {
		t.Fatal(repair)
	}
	if doc.Get(retainedFilter(at), "startedAt.$gt") != at.Add(-72*time.Hour) || doc.Get(recoveryFilter(at), "requestedAt.$lte") != at.Add(-10*time.Second) {
		t.Fatal("retention/recovery boundary")
	}
	for _, key := range []string{"nextAttemptAt.$lte", "lockedUntil.$lte", "expiresAt.$gt"} {
		if doc.Get(claimFilter(at), key) != at {
			t.Fatal(key)
		}
	}
	r := M{"_id": "r", "sessionID": "s", "channelID": "c", "userID": "u", "requestedAt": dateValue(at)}
	q := eligibleFilter(r)
	if len(doc.Array(q, "$or")) != 1 || doc.Get(q, "$or.0.recordedAt.$lte") != at || q["userID"] != "u" || doc.Get(q, "queuedRequestIDs.$ne") != "r" {
		t.Fatal(q)
	}
	r["includeFuture"] = true
	if doc.Get(eligibleFilter(r), "$or.1.eligibleRequestIDs") != "r" {
		t.Fatal("live future eligibility")
	}
	for _, tc := range []struct {
		n       int
		ongoing bool
		status  string
		delay   time.Duration
	}{
		{200, false, "active", 0}, {199, true, "active", time.Second}, {0, false, "completed", time.Second},
	} {
		result := admissionResult(tc.n, tc.ongoing, at)
		if result["status"] != tc.status || result["nextAttemptAt"] != at.Add(tc.delay) {
			t.Fatal(result)
		}
	}
}

func TestBanReplaysDeduplicateByRequestAndUser(t *testing.T) {
	now := time.UnixMilli(1800000000000)
	follower := M{"_id": "1", "channelID": "<雪&>", "sessionID": "s", "userID": "🦊", "eventID": "e1", "followedAt": dateValue(now.Add(-day))}
	request := M{"_id": "r", "requestedAt": dateValue(now), "expiresAt": dateValue(now.Add(time.Hour))}
	id, action := raidBan(follower, request, now)
	hash := sha256.Sum256([]byte(`["<雪&>","r:🦊","ban"]`))
	if id != hex.EncodeToString(hash[:]) || action["authorization"] != "manual" || action["raidFollowerID"] != "1" || action["raidSessionID"] != "s" {
		t.Fatal(id, action)
	}
	follower["_id"], follower["eventID"] = "2", "e2"
	retry, later := raidBan(follower, request, now.Add(30*time.Minute))
	if retry != id || later["expiresAt"] != action["expiresAt"] || later["authorizedAt"] != action["authorizedAt"] {
		t.Fatal("replay changed fixed authority")
	}
	request["_id"] = "new"
	if next, _ := raidBan(follower, request, now); next == id {
		t.Fatal("unrelated requests collided")
	}
	wire, err := bson.Marshal(action)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"authorizedAt", "followedAt", "expiresAt", "purgeAt", "createdAt", "lockedUntil", "nextAttemptAt"} {
		if _, ok := bson.Raw(wire).Lookup(field).DateTimeOK(); !ok {
			t.Fatal(field)
		}
	}
	if cancelled, err := ActionCancelled(t.Context(), nil, M{"kind": "ban", "authorization": "manual", "followedAt": now}); cancelled || err != nil {
		t.Fatal("ordinary manual ban should bypass session fence")
	}
}

func TestLiveAuthorizationAndCarryover(t *testing.T) {
	now := time.UnixMilli(1800000000000)
	session := M{"_id": "s", "captureUntil": now.Add(time.Minute)}
	target := banTarget{session: "s", origin: "live", future: true}
	state := M{"raidSessionID": "s", "mode": "protection", "expiresAt": now.UnixMilli() + 1}
	if paid, future, err := target.authorize(session, state, nil, "free", now); err != nil || paid || !future {
		t.Fatal(paid, future, err)
	}
	if _, _, err := target.authorize(session, state, nil, "free", now.Add(time.Millisecond)); err == nil {
		t.Fatal("expired mode")
	}
	state["mode"] = "silent"
	if _, _, err := target.authorize(session, state, nil, "free", now); err == nil {
		t.Fatal("free silent activation")
	}
	prior := M{"status": "active", "includeFuture": true, "origin": "live", "userID": ""}
	if _, future, err := target.authorize(session, nil, prior, "free", now); err != nil || !future {
		t.Fatal("accepted replay", err)
	}
	target.origin = "history"
	if _, _, err := target.authorize(session, state, prior, "pro", now); err != conflict {
		t.Fatal("target reuse")
	}
	if _, _, err := target.authorize(session, state, nil, "free", now); err == nil {
		t.Fatal("free history")
	}
	target.user = "u"
	if _, _, err := target.authorize(session, state, nil, "premium", now); err == nil {
		t.Fatal("premium individual")
	}
	if _, future, err := target.authorize(session, state, nil, "pro", now); err != nil || future {
		t.Fatal("pro individual", err)
	}
	marker := M{"createdAt": now.UnixMilli(), "channelID": "c", "channelName": "雪"}
	state["mode"] = "attack"
	if out := raidState(marker, session, nil, state, now.UnixMilli()); out["mode"] != "protection" || ms(out["expiresAt"]) != now.UnixMilli()+60000 {
		t.Fatal(out)
	}
	settings := M{"resetAttackOnNewRaid": false}
	if out := raidState(marker, session, settings, state, now.UnixMilli()); out["mode"] != "attack" || out["expiresAt"] != state["expiresAt"] || out["raidRequestID"] != nil {
		t.Fatal(out)
	}
	state["raidRequestID"] = "r"
	if !activated(state, "r", now) || activated(state, "other", now) || activated(state, "r", now.Add(time.Millisecond)) {
		t.Fatal("recovery fence")
	}
}

func TestProjectionVersionAndResetToken(t *testing.T) {
	state := M{"version": "observed", "channelName": "雪🌎"}
	for _, kind := range []string{"transition", "refresh", "manual", "raid", "session_attack"} {
		args, err := projectionArgs("c", M{"type": kind, "state": state, "moderationExpiresAt": int64(42), "preserveExpiry": true})
		if err != nil {
			t.Fatal(err)
		}
		var decoded M
		if err = json.Unmarshal([]byte(str(args[2])), &decoded); err != nil {
			t.Fatal(err)
		}
		if kind == "refresh" && decoded["version"] != "observed" || kind != "refresh" && !doc.IsUUID(str(decoded["version"])) {
			t.Fatal(kind, decoded)
		}
		if (args[3] == int64(42)) != (kind == "refresh" || kind == "transition") || (args[4] == "1") != (kind == "manual") {
			t.Fatal(args)
		}
		if state["version"] != "observed" || decoded["channelName"] != "雪🌎" {
			t.Fatal(state)
		}
	}
	token := `{ "version": "abc","name":"雪" }`
	args, err := projectionArgs("c", M{"type": "reset", "token": token})
	if err != nil || args[2] != token {
		t.Fatal("must compare exact Redis bytes")
	}
	if err := ApplyRaidSessionMarker(t.Context(), &core.Env{Clock: &fixtureClock{now: epoch}}, M{"eventID": "x", "createdAt": 1, "expiresAt": 2}); err != nil {
		t.Fatal(err)
	}
	if err := ApplyRaidSessionMarker(t.Context(), nil, M{"eventID": "x", "createdAt": math.NaN(), "expiresAt": 2}); err == nil {
		t.Fatal("invalid identity")
	}
}
