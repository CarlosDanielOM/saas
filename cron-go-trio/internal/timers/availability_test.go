package timers

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type testClock struct {
	core.RealClock
	now time.Time
}

func (c *testClock) Now() time.Time { return c.now }

// Model only the predicates and dot updates used by the availability service.
type testStore struct {
	row       bson.M
	conflicts int
	lookups   []bson.M
}

func (m *testStore) find(_ context.Context, a adapter, filter bson.M, limit int64, projection bson.M) ([]bson.M, error) {
	m.lookups = append(m.lookups, filter)
	if due, ok := filter["availability.nextAt"]; ok {
		if a.collection != "commands" || doc.Time(m.row, "availability.nextAt").After(doc.Time(due, "$lte")) || m.row["availability"] == nil {
			return nil, nil
		}
		if limit != 100 || doc.Int(projection, "channelID") != 1 {
			return nil, errors.New("incorrect due scan")
		}
	}
	return []bson.M{doc.Map(doc.Clone(m.row))}, nil
}

func (m *testStore) update(_ context.Context, a adapter, filter, update bson.M) (bool, error) {
	if filter["_id"] != m.row["_id"] || filter["channelID"] != m.row["channelID"] {
		return false, errors.New("wrong identity")
	}
	if clauses, ok := filter["$or"]; ok {
		if doc.Time(m.row, "availabilityLease.until").After(doc.Time(doc.Map(doc.Array(clauses)[1])["availabilityLease.until"], "$lte")) {
			return false, nil
		}
	}
	if _, ok := filter[a.enabled]; ok && m.conflicts > 0 {
		m.conflicts--
		return false, nil
	}
	for _, k := range []string{"availability.token", "availabilityLease.token", a.enabled} {
		if value, ok := filter[k]; ok {
			if doc.Map(value) != nil {
				if _, present := doc.Lookup(m.row, k); present {
					return false, nil
				}
				continue
			}
			if value != doc.Get(m.row, k) {
				return false, nil
			}
		}
	}
	for k, v := range doc.Map(update, "$set") {
		if parent, child, nested := strings.Cut(k, "."); nested {
			doc.Map(m.row, parent)[child] = v
		} else {
			m.row[k] = v
		}
	}
	for k := range doc.Map(update, "$unset") {
		delete(m.row, k)
	}
	return true, nil
}

func newFixture() (*Availability, *testStore, *testClock) {
	clock := &testClock{now: time.Unix(1000, 0).UTC()}
	store := &testStore{row: bson.M{"_id": bson.NewObjectID(), "channelID": "7", "enabled": true, "cmd": "Étoile.⭐"}}
	svc := &Availability{env: &core.Env{Clock: clock}, db: store}
	return svc, store, clock
}

func TestTimedChangeRetriesExtendsAndRestoresAfterDowntime(t *testing.T) {
	s, m, clock := newFixture()
	m.conflicts = 1
	var published []bool
	s.publish = func(_ context.Context, _ adapter, row bson.M) error {
		published = append(published, doc.Bool(row, "enabled"))
		if len(published) == 1 {
			return errors.New("cache offline")
		}
		return nil
	}
	secs := 45.0
	change := func() (Change, error) { return s.Set(t.Context(), "command", "7", "!Étoile.⭐", false, &secs) }
	if _, err := change(); err == nil || !strings.Contains(err.Error(), "synchronization will retry automatically: cache offline") {
		t.Fatal(err)
	}
	if len(m.lookups) != 3 || m.lookups[0]["cmd"] != (bson.Regex{Pattern: `^Étoile\.⭐$`, Options: "i"}) || doc.String(m.lookups[0], "activation.$ne") != "keyword" {
		t.Fatal(m.lookups)
	}
	if m.row["availabilityLease"] != nil || !doc.Time(m.row, "availability.nextAt").Equal(clock.now.Add(30*time.Second)) {
		t.Fatal(m.row)
	}
	clock.now = clock.now.Add(30 * time.Second)
	if err := s.Recover(t.Context()); err != nil || doc.Bool(m.row, "availability.pending") {
		t.Fatal(m.row, err)
	}
	result, err := change()
	if err != nil || result.Changed || result.ID != m.row["_id"].(bson.ObjectID).Hex() || !doc.Bool(m.row, "availability.previousEnabled") {
		t.Fatal(result, err, m.row)
	}
	if !doc.Time(m.row, "availability.nextAt").Equal(clock.now.Add(45 * time.Second)) {
		t.Fatal("extension lost")
	}
	clock.now = clock.now.Add(time.Hour)
	m.row["availabilityLease"] = bson.M{"token": "crashed", "until": clock.now.Add(time.Second)}
	if err = s.Recover(t.Context()); err != nil || doc.Bool(m.row, "enabled") {
		t.Fatal("stole unexpired lease", err)
	}
	clock.now = clock.now.Add(time.Second)
	if err = s.Recover(t.Context()); err != nil || m.row["availability"] != nil || m.row["availabilityLease"] != nil || !doc.Bool(m.row, "enabled") {
		t.Fatal(m.row, err)
	}
	if !reflect.DeepEqual(published, []bool{false, false, false, true}) {
		t.Fatal(published)
	}
}

func TestManualEditDuringSyncReplacesToken(t *testing.T) {
	s, m, clock := newFixture()
	calls := 0
	s.publish = func(_ context.Context, _ adapter, row bson.M) error {
		calls++
		if calls == 1 {
			m.row["enabled"] = true
			m.row["availability"] = newState(true, clock.now, nil)
		} else if !doc.Bool(row, "enabled") {
			t.Error("did not reread new state")
		}
		return nil
	}
	secs := 5.0
	if _, err := s.Set(t.Context(), "command", "7", "Étoile.⭐", false, &secs); err != nil || calls != 2 || m.row["availability"] != nil {
		t.Fatal(err, m.row, calls)
	}
}

func TestRetryCannotDelayRestorationAndConflictsAreBounded(t *testing.T) {
	s, m, clock := newFixture()
	s.publish = func(context.Context, adapter, bson.M) error { return errors.New("offline") }
	secs := 3.0
	m.conflicts = 5
	if _, err := s.Set(t.Context(), "command", "7", "x", false, &secs); err == nil || !strings.Contains(err.Error(), "concurrently") || len(m.lookups) != 5 {
		t.Fatal(err)
	}
	if _, err := s.Set(t.Context(), "command", "7", "x", false, &secs); err == nil || !doc.Time(m.row, "availability.nextAt").Equal(clock.now.Add(3*time.Second)) {
		t.Fatal(err, m.row)
	}
}

type testReward struct {
	auth     error
	response *twitch.Response
	calls    int
	req      twitch.Request
}

func (tw *testReward) StreamerCredential(_ context.Context, channel string, _ twitch.Secret) (twitch.Credential, error) {
	return twitch.Credential{Role: twitch.RoleStreamer, UserID: channel}, tw.auth
}
func (tw *testReward) Helix(_ context.Context, cred twitch.Credential, r twitch.Request) (*twitch.Response, error) {
	tw.calls++
	tw.req = r
	if cred.Role != twitch.RoleStreamer || cred.UserID != "7" {
		return nil, errors.New("wrong credential")
	}
	return tw.response, nil
}

func TestRewardRequiresStreamerAndExplicitConfirmation(t *testing.T) {
	tw := &testReward{auth: &twitch.AuthError{Message: "reauthorize"}}
	p := publisher{tw: tw}
	row := bson.M{"channelID": "7", "rewardID": "🍵", "createdFor": "twitch", "isEnabled": false}
	publish := func() error { return p.publish(t.Context(), targets[1], row) }
	if err := publish(); err == nil || err.Error() != "reauthorize" || tw.calls != 0 {
		t.Fatal(err, tw.calls)
	}
	tw.auth = nil
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{401, `{"message":"refused"}`, "refused"},
		{200, `{"data":[{}]}`, "Twitch did not confirm the reward state"},
		{200, `{"data":[{"is_enabled":true}]}`, "Twitch did not confirm the reward state"},
		{200, `{"data":[{"is_enabled":false}]}`, ""},
	} {
		tw.response = &twitch.Response{Status: tc.status, Body: []byte(tc.body)}
		err := publish()
		if (err == nil) != (tc.want == "") || err != nil && err.Error() != tc.want {
			t.Fatal(tc, err)
		}
	}
	if tw.calls != 4 || tw.req.Method != http.MethodPatch || tw.req.Timeout != 15*time.Second || tw.req.Query.Get("id") != "🍵" || tw.req.Query.Get("broadcaster_id") != "7" || tw.req.Path != "channel_points/custom_rewards" || !reflect.DeepEqual(tw.req.JSON, map[string]bool{"is_enabled": false}) {
		t.Fatal(tw.calls, tw.req)
	}
}

func TestLegacyTriggerRequiresExactEventSubLookup(t *testing.T) {
	s, store, _ := newFixture()
	row := bson.M{"eventsubID": "es", "channelID": "7", "rewardID": "r", "type": "trigger", "isEnabled": true, "availability": bson.M{"token": "x"}}
	legacy, err := s.prepareReward(t.Context(), row)
	if err != nil || !legacy || row["createdFor"] != "twitch" || !reflect.DeepEqual(store.lookups, []bson.M{{
		"id": "es", "type": "channel.channel_points_custom_reward_redemption.add", "channelID": "7", "condition.broadcaster_user_id": "7", "condition.reward_id": "r",
	}}) {
		t.Fatal(row, store.lookups, err)
	}
	for _, platform := range []any{nil, "", "other", "twitch"} {
		row["createdFor"] = platform
		if ok, err := s.prepareReward(t.Context(), row); ok || err != nil || row["createdFor"] != platform {
			t.Fatal(row, err)
		}
	}
	delete(row, "createdFor")
	for _, key := range []string{"channelID", "eventsubID", "rewardID", "type", "availability", "isEnabled"} {
		prev := row[key]
		delete(row, key)
		if ok, err := s.prepareReward(t.Context(), row); ok || !errors.Is(err, errUnsupportedReward) {
			t.Fatal(key, err)
		}
		row[key] = prev
	}
	if len(store.lookups) != 1 {
		t.Fatal(store.lookups)
	}
}
