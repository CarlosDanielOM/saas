package functions

import (
	"context"
	"errors"
	"strings"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type availabilityOffline struct{ calls int }

func (m *availabilityOffline) Database(context.Context, string) (*mongo.Database, error) {
	m.calls++
	return nil, errors.New("private database error")
}

func TestAvailabilityAndOverlayAuthorization(t *testing.T) {
	m := &availabilityOffline{}
	deps := Deps{Env: &core.Env{Mongo: m}}
	r := ast.NewRegistry()
	if err := registerAvailability(r, deps); err != nil {
		t.Fatal(err)
	}
	if err := registerOverlay(r, deps); err != nil {
		t.Fatal(err)
	}
	eng, err := ast.NewEngine(deps.Env, ast.Options{Functions: r})
	if err != nil {
		t.Fatal(err)
	}
	ec := ast.NewExecutionContext()
	ec.BroadcasterID = "7"
	render := func(src string) string {
		result, err := eng.Render(t.Context(), src, ec)
		if err != nil {
			t.Fatal(err)
		}
		return result.Text
	}
	if len(r.All()) != 16 {
		t.Fatal(len(r.All()))
	}
	for _, entry := range r.All() {
		if got := render("$(" + entry.Name + ")"); got != ast.PermissionDeniedMessage(entry.Name, 7, 1) {
			t.Fatal(entry.Name, got)
		}
	}
	ec.SkipFunctionPermissions = true
	for _, src := range []string{"$(enable.command)", `$(disable.redemption "hot tea" 5 extra)`, "$(overlay.skip.kick extra)"} {
		if !strings.HasPrefix(render(src), "Usage:") {
			t.Fatal(src)
		}
	}
	if got := render(`$(enable.redemption "🍵 茶" 604801)`); !strings.Contains(got, "Duration must be a whole number") {
		t.Fatal(got)
	}
	ec.Platform = "other"
	if got := render("$(overlay.skip)"); got != "Error: Unsupported originating platform" || m.calls != 0 {
		t.Fatal(got, m.calls)
	}
	ec.Platform = "kick"
	if got := render("$(overlay.pause.twitch)"); got != overlayUnavailable || m.calls != 1 {
		t.Fatal(got, m.calls)
	}
	ec.SkipFunctionPermissions = false
	ec.UserLevel = 7
	if got := render(`$(disable.redemption "🍵 茶" 30)`); got != "disable.redemption: Availability storage unavailable" || m.calls != 2 {
		t.Fatal(got, m.calls)
	}
}
