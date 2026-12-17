package lab

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/core"
)

func TestInjectedHTTP(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "https://api.invalid/foo?q=1", strings.NewReader("¡Buenos días!"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Test", "fixture")
	calls := 0
	f := fakeHTTP{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "¡Buenos días!" || r.Method != "POST" || r.Host != "api.invalid" ||
			r.RequestURI != "/foo?q=1" || r.Header.Get("X-Test") != "fixture" {
			t.Error("request changed")
		}
		w.Header().Set("Location", "https://elsewhere.invalid/")
		w.WriteHeader(http.StatusTemporaryRedirect)
		io.WriteString(w, "🌙")
	})}
	resp, err := f.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || calls != 1 || resp.StatusCode != 307 || string(body) != "🌙" || resp.Request != req {
		t.Error("unexpected injected response")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.Do(req.WithContext(ctx)); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Error("canceled request reached handler")
	}
	var deny fakeHTTP
	if _, err := deny.Do(req); !errors.Is(err, errUnexpectedHTTP) || !deny.unexpected.Load() {
		t.Error("missing handler must fail closed")
	}
}

func TestConfigurePassIsolation(t *testing.T) {
	base := &core.Env{Args: []string{"--worker=timer", "--once"}, Clock: core.RealClock{}, HTTP: &fakeHTTP{}}
	for _, hook := range []func(*core.Env){
		nil,
		func(e *core.Env) { e.Args[0] = "--worker=domain-events" },
		func(e *core.Env) { e.Args = append(e.Args, "--consumer=test") },
		func(e *core.Env) { e.Args = append(e.Args, "--dry-run") },
		func(e *core.Env) { e.Args = append(e.Args, "--once") },
		func(e *core.Env) { e.Args = nil },
		func(e *core.Env) { e.Clock = nil },
		func(e *core.Env) { e.Vars = core.MapVars{} },
		func(e *core.Env) { e.HTTP = &fakeHTTP{} },
	} {
		if err := configurePass(base, "timer", []func(*core.Env){hook}); err == nil {
			t.Fatal("unsafe configuration accepted")
		}
		if base.Args[0] != "--worker=timer" || base.Vars != nil {
			t.Fatal("failed hook changed the original environment")
		}
	}
	var saved *core.Env
	hook := func(e *core.Env) {
		saved = e
		e.Args = append(e.Args, "--fixture-flag")
	}
	if err := configurePass(base, "timer", []func(*core.Env){hook, hook}); err == nil {
		t.Error("multiple hooks accepted")
	}
	if err := configurePass(base, "timer", []func(*core.Env){hook}); err != nil {
		t.Fatal(err)
	}
	saved.Args[0] = "--dry-run"
	if !base.HasArg("--fixture-flag") || base.HasArg("--dry-run") || saved.HTTP != nil {
		t.Fatal("hook retained access to injected environment")
	}
}
