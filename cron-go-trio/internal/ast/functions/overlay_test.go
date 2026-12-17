package functions

import (
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type overlayTransport func(*http.Request) (*http.Response, error)

func (f overlayTransport) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestOverlayLinkedOwnerAndProvider(t *testing.T) {
	if !reflect.DeepEqual(overlayOwnerFilter("kick", "1"), bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "kick", "id": "1"}}}) {
		t.Fatal("owner not resolved using one account")
	}
	owner := bson.M{"accounts": bson.A{bson.M{"type": "kick", "id": "1"}, bson.M{"type": "twitch", "id": "2"}}}
	if overlayChannel("kick", "1", owner) != "2" || overlayChannel("twitch", "1", owner) != "1" || overlayChannel("kick", "1", nil) != "" {
		t.Fatal("wrong owner")
	}
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{0, "", overlayUnavailable},
		{403, `{"message":"非公開"}`, "Error: 非公開"},
		{502, `{}`, "Error: Overlay control failed"},
		{200, `not-json`, overlayUnavailable},
		{200, `{}`, ""},
	} {
		calls := 0
		env := &core.Env{Vars: core.MapVars{"NODE_ENV": "production"}, HTTP: overlayTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			deadline, ok := r.Context().Deadline()
			raw, err := io.ReadAll(r.Body)
			if err != nil || !ok || time.Until(deadline) > 10*time.Second || r.URL.String() != "http://dima-server:3000/overlay-studio/2/queue" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("Content-Type") != "application/json" || string(raw) != `{"action":"skip","platform":"kick"}` {
				t.Fatal("invalid overlay request")
			}
			if tc.status == 0 {
				return nil, errors.New("offline")
			}
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		if got := overlayPost(t.Context(), env, "fixture", "2", "skip", "kick"); got != tc.want || calls != 1 {
			t.Fatal(tc, got, calls)
		}
	}
}
