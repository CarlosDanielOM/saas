package commands

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestActivityRowsAndAccountDeletion(t *testing.T) {
	now := time.Unix(10000000, 0)
	in := ast.ActivityInput{Kind: "command", Name: " !🎤 ", ChannelID: "42", Text: "token=testing1234 me@example.test " + strings.Repeat("🎵", 320), DedupeKey: "evt:reference:/0:song", Data: map[string]any{"test.1": "pwd=abcd", "a": true}}
	row := activityRow(in, now)
	if row["_id"] != activityRow(in, now)["_id"] || row["name"] != "!🎤" || row["expiresAt"] != now.Add(retention) {
		t.Fatal(row)
	}
	if text := doc.String(row, "text"); !strings.HasPrefix(text, "token=[redacted] [email] ") || doc.RuneCount(text) != 300 || doc.String(row, "data.test_1") != "pwd=[redacted]" {
		t.Fatal(text, row)
	}
	rows := []bson.M{row, {"channelID": "gone"}, {"channelID": ""}, {"channelID": "42"}}
	kept, err := withAccounts(t.Context(), rows, func(_ context.Context, ids []string) (map[string]bool, error) {
		if len(ids) != 2 {
			t.Fatal(ids)
		}
		return map[string]bool{"42": true}, nil
	})
	if err != nil || len(kept) != 3 || kept[1]["channelID"] != "" {
		t.Fatal(kept, err)
	}
	kept, err = withAccounts(t.Context(), rows, func(context.Context, []string) (map[string]bool, error) { return nil, errors.New("offline") })
	if err == nil || len(kept) != 0 {
		t.Fatal("lookup failure must not write", kept, err)
	}
}

type pausedClock struct{ core.RealClock }

func (pausedClock) After(time.Duration) <-chan time.Time { return nil }

func TestActivityDisabledBoundAndDrain(t *testing.T) {
	vars := core.MapVars{"ACTIVITY_LOG_ENABLED": "false"}
	env := &core.Env{Vars: vars, Clock: pausedClock{}}
	r := newRecorder(env)
	total := 0
	r.sink = func(_ context.Context, _ *core.Env, rows []bson.M) error {
		if len(rows) > 200 {
			t.Error("oversized batch")
		}
		total += len(rows)
		return nil
	}
	input := ast.ActivityInput{Name: "test", Kind: "command"}
	r.RecordActivity(input)
	if r.idle != nil {
		t.Fatal("started despite disabled activity")
	}
	vars["ACTIVITY_LOG_ENABLED"] = "true"
	for range backlog + 1 {
		r.RecordActivity(input)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := r.close(ctx); err != nil {
		t.Fatal(err)
	}
	if total != backlog {
		t.Fatal(total)
	}
	r.RecordActivity(input)
	if r.idle != nil {
		t.Fatal("restarted after close")
	}
}
