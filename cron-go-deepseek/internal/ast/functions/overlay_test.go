package functions

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

type overlayLookupCall struct {
	platformName  string
	broadcasterID string
}

type overlayFakeOwnerLookup struct {
	calls  []overlayLookupCall
	found  bool
	linked string
	err    error
}

func (l *overlayFakeOwnerLookup) lookup(_ context.Context, _ *platform.Env, platformName, broadcasterID string) (bool, string, error) {
	l.calls = append(l.calls, overlayLookupCall{platformName: platformName, broadcasterID: broadcasterID})
	return l.found, l.linked, l.err
}

type overlayTokenCall struct {
	id                  string
	accountType         string
	rejectedAccessToken string
}

type overlayFakeTwitch struct {
	token string
	err   error
	calls []overlayTokenCall
}

func (f *overlayFakeTwitch) Helix(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
	return platform.HelixResponse{}, errors.New("overlay test: unexpected Helix call")
}

func (f *overlayFakeTwitch) GetAccountTokenByID(_ context.Context, id, accountType, rejectedAccessToken string) (string, error) {
	f.calls = append(f.calls, overlayTokenCall{id: id, accountType: accountType, rejectedAccessToken: rejectedAccessToken})
	return f.token, f.err
}

type overlayHelixOnlyTwitch struct{}

func (overlayHelixOnlyTwitch) Helix(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
	return platform.HelixResponse{}, errors.New("overlay test: unexpected Helix call")
}

type overlayRecordedRequest struct {
	method           string
	endpoint         string
	header           http.Header
	body             []byte
	hasDeadline      bool
	timeoutRemaining time.Duration
}

type overlayFakeDoer struct {
	calls   []overlayRecordedRequest
	handler func(ctx context.Context, req *http.Request, body []byte) (*http.Response, error)
}

func (d *overlayFakeDoer) Do(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}
	recorded := overlayRecordedRequest{
		method:   req.Method,
		endpoint: req.URL.String(),
		header:   req.Header.Clone(),
		body:     append([]byte(nil), body...),
	}
	if deadline, ok := req.Context().Deadline(); ok {
		recorded.hasDeadline = true
		recorded.timeoutRemaining = time.Until(deadline)
	}
	d.calls = append(d.calls, recorded)
	if d.handler == nil {
		return nil, errors.New("overlay test: unexpected HTTP request")
	}
	return d.handler(req.Context(), req, body)
}

func overlayResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

type overlayTrackingBody struct {
	reader *strings.Reader
	closed bool
}

func (b *overlayTrackingBody) Read(p []byte) (int, error) {
	return b.reader.Read(p)
}

func (b *overlayTrackingBody) Close() error {
	b.closed = true
	return nil
}

type overlayFailingReader struct{}

func (overlayFailingReader) Read([]byte) (int, error) {
	return 0, errors.New("lectura caída ñ😀")
}

func overlayTestContext(platformName, broadcasterID string, level int, enforce bool) *ast.Context {
	ctx := ast.NewContext()
	ctx.Platform = platformName
	ctx.BroadcasterID = broadcasterID
	ctx.UserLevel = level
	ctx.EnforceFunctionPermissions = enforce
	return ctx
}

func overlayTestRegistry(t *testing.T, lookup overlayOwnerLookupFunc) *ast.Registry {
	t.Helper()
	registry := ast.NewRegistry()
	if err := overlayRegister(registry, Adapters{}, lookup); err != nil {
		t.Fatalf("overlayRegister: %v", err)
	}
	return registry
}

func overlayCallHandler(t *testing.T, registry *ast.Registry, name string, call *ast.Call, args []ast.Value) string {
	t.Helper()
	handler, _, ok := registry.Lookup(name)
	if !ok {
		t.Fatalf("missing overlay function %q", name)
	}
	value, err := handler(context.Background(), call, args)
	if err != nil {
		t.Fatalf("%s handler error: %v", name, err)
	}
	return ValueString(value)
}

func TestOverlayRegistrationMetadata(t *testing.T) {
	registry := ast.NewRegistry()
	if err := overlayRegister(registry, Adapters{}, (&overlayFakeOwnerLookup{}).lookup); err != nil {
		t.Fatalf("overlayRegister: %v", err)
	}
	actions := []string{"skip", "pause", "resume", "clear"}
	scopes := []string{"all", "twitch", "kick"}
	wantNames := make([]string, 0, 12)
	for _, action := range actions {
		for _, scope := range scopes {
			name := "overlay." + action
			if scope != "all" {
				name += "." + scope
			}
			wantNames = append(wantNames, name)
		}
	}
	if got := registry.Names(); !reflect.DeepEqual(got, wantNames) {
		t.Fatalf("registered names = %v, want %v", got, wantNames)
	}
	behaviors := map[string]string{
		"skip":   "Stops current event playback and advances the queue",
		"pause":  "Holds new playback while the current event finishes",
		"resume": "Continues held playback",
		"clear":  "Removes pending events while current playback continues",
	}
	for _, action := range actions {
		for _, scope := range scopes {
			name := "overlay." + action
			if scope != "all" {
				name += "." + scope
			}
			meta, ok := registry.GetMetadata(name)
			if !ok {
				t.Fatalf("missing metadata for %s", name)
			}
			scopeText := "all event origins"
			if scope != "all" {
				scopeText = scope + " events only"
			}
			wantDescription := behaviors[action] + ". Applies to " + scopeText + " across this owner’s Global Overlay scenes."
			if meta.Description != wantDescription {
				t.Fatalf("%s description = %q, want %q", name, meta.Description, wantDescription)
			}
			if meta.Syntax != name || meta.Category != "overlay" {
				t.Fatalf("%s syntax/category = %q/%q", name, meta.Syntax, meta.Category)
			}
			if !reflect.DeepEqual(meta.Examples, []string{name}) {
				t.Fatalf("%s examples = %#v", name, meta.Examples)
			}
			if meta.MinUserLevel != 7 || meta.PlanTier != ast.PlanFree {
				t.Fatalf("%s permission/plan = %d/%q", name, meta.MinUserLevel, meta.PlanTier)
			}
			wantDestructive := action == "skip" || action == "clear"
			if meta.Destructive != wantDestructive {
				t.Fatalf("%s destructive = %v, want %v", name, meta.Destructive, wantDestructive)
			}
			wantKeywords := []string{"overlay", action, scope, "queue", "superposición", "cola"}
			if !reflect.DeepEqual(meta.Keywords, wantKeywords) {
				t.Fatalf("%s keywords = %#v, want %#v", name, meta.Keywords, wantKeywords)
			}
			if len(meta.Aliases) != 0 || len(meta.Surfaces) != 0 {
				t.Fatalf("%s unexpected aliases/surfaces: %#v/%#v", name, meta.Aliases, meta.Surfaces)
			}
		}
	}
}

func TestOverlayGroupRegistersAvailability(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerOverlay(registry, Adapters{}); err != nil {
		t.Fatalf("registerOverlay: %v", err)
	}
	names := registry.Names()
	if len(names) != 16 {
		t.Fatalf("registered %d functions, want 16: %v", len(names), names)
	}
	for _, name := range []string{"overlay.skip", "overlay.skip.twitch", "overlay.skip.kick", "overlay.clear", "enable.command", "disable.command", "enable.redemption", "disable.redemption"} {
		if !registry.Exists(name) {
			t.Fatalf("missing %s after registerOverlay: %v", name, names)
		}
	}
}

func TestOverlayHandlerUsagePermissionsAndPlatform(t *testing.T) {
	lookup := &overlayFakeOwnerLookup{found: false}
	registry := overlayTestRegistry(t, lookup.lookup)
	env := &platform.Env{Vars: platform.MapVars{}}

	call := &ast.Call{Env: env, Context: overlayTestContext("twitch", "channel", 7, true)}
	if got := overlayCallHandler(t, registry, "overlay.skip", call, []ast.Value{"extra"}); got != "Usage: $(overlay.skip)" {
		t.Fatalf("usage = %q", got)
	}
	if len(lookup.calls) != 0 {
		t.Fatalf("usage called lookup: %#v", lookup.calls)
	}

	denied := &ast.Call{Env: env, Context: overlayTestContext("twitch", "channel", 6, true)}
	if got := overlayCallHandler(t, registry, "overlay.skip", denied, nil); got != "Error: Moderator permission required" {
		t.Fatalf("permission = %q", got)
	}
	if len(lookup.calls) != 0 {
		t.Fatalf("permission denial called lookup: %#v", lookup.calls)
	}

	unsupported := &ast.Call{Env: env, Context: overlayTestContext("youtube", "channel", 7, true)}
	if got := overlayCallHandler(t, registry, "overlay.pause", unsupported, nil); got != "Error: Unsupported originating platform" {
		t.Fatalf("unsupported platform = %q", got)
	}
	if len(lookup.calls) != 0 {
		t.Fatalf("unsupported platform called lookup: %#v", lookup.calls)
	}

	authored := &ast.Call{Env: env, Context: overlayTestContext("twitch", "canal-ñ😀", 1, false)}
	if got := overlayCallHandler(t, registry, "overlay.resume", authored, nil); got != "Error: Overlay owner account unavailable" {
		t.Fatalf("authored fallback = %q", got)
	}
	if len(lookup.calls) != 1 || lookup.calls[0] != (overlayLookupCall{platformName: "twitch", broadcasterID: "canal-ñ😀"}) {
		t.Fatalf("authored lookup calls = %#v", lookup.calls)
	}
}

func TestOverlayEvaluatorPermissionGate(t *testing.T) {
	lookup := &overlayFakeOwnerLookup{found: false}
	registry := overlayTestRegistry(t, lookup.lookup)
	parsed := ast.Parse("$(overlay.skip)")
	if parsed.Error != "" {
		t.Fatalf("Parse error: %q", parsed.Error)
	}
	env := &platform.Env{Vars: platform.MapVars{}}
	deniedContext := overlayTestContext("twitch", "channel", 6, true)
	value, err := ast.EvaluateNode(context.Background(), parsed.Ast, &ast.Call{Env: env, Context: deniedContext}, registry)
	if err != nil {
		t.Fatalf("EvaluateNode error: %v", err)
	}
	wantDenied := ast.BuildPermissionDeniedMessage("overlay.skip", 7, 6)
	if ValueString(value) != wantDenied {
		t.Fatalf("permission gate = %q, want %q", ValueString(value), wantDenied)
	}
	if len(lookup.calls) != 0 {
		t.Fatalf("permission gate called lookup: %#v", lookup.calls)
	}
	authoredContext := overlayTestContext("twitch", "canal-ñ😀", 1, false)
	value, err = ast.EvaluateNode(context.Background(), parsed.Ast, &ast.Call{Env: env, Context: authoredContext}, registry)
	if err != nil {
		t.Fatalf("EvaluateNode authored error: %v", err)
	}
	if ValueString(value) != "Error: Overlay owner account unavailable" {
		t.Fatalf("authored value = %q", ValueString(value))
	}
	if len(lookup.calls) != 1 {
		t.Fatalf("authored lookup calls = %#v", lookup.calls)
	}
}

func TestOverlayRegisterAllActionsAndScopes(t *testing.T) {
	actions := []string{"skip", "pause", "resume", "clear"}
	scopes := []string{"all", "twitch", "kick"}
	for _, action := range actions {
		for _, scope := range scopes {
			name := "overlay." + action
			if scope != "all" {
				name += "." + scope
			}
			t.Run(name, func(t *testing.T) {
				origin := "twitch"
				broadcaster := "canal-all-😀"
				linked := "linked-unused-ñ"
				expectedChannel := broadcaster
				if scope == "twitch" {
					broadcaster = "canal-twitch-ñ"
					expectedChannel = broadcaster
				} else if scope == "kick" {
					origin = "kick"
					broadcaster = "canal-kick-ñ"
					linked = "linked-owner-ñ😀"
					expectedChannel = linked
				}
				lookup := &overlayFakeOwnerLookup{found: true, linked: linked}
				twitch := &overlayFakeTwitch{token: "token-ñ😀"}
				doer := &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
					return overlayResponse(200, `{"message":"ignored on success"}`), nil
				}}
				env := &platform.Env{
					Vars:   platform.MapVars{"INTERNAL_API_URL": "http://internal.test"},
					Twitch: twitch,
					HTTP:   doer,
				}
				registry := overlayTestRegistry(t, lookup.lookup)
				call := &ast.Call{Env: env, Context: overlayTestContext(origin, broadcaster, 7, true)}
				if got := overlayCallHandler(t, registry, name, call, nil); got != "" {
					t.Fatalf("result = %q, want empty", got)
				}
				if len(lookup.calls) != 1 || lookup.calls[0] != (overlayLookupCall{platformName: origin, broadcasterID: broadcaster}) {
					t.Fatalf("lookup calls = %#v", lookup.calls)
				}
				if len(twitch.calls) != 1 || twitch.calls[0] != (overlayTokenCall{id: expectedChannel, accountType: "twitch"}) {
					t.Fatalf("token calls = %#v, want id %q", twitch.calls, expectedChannel)
				}
				if len(doer.calls) != 1 {
					t.Fatalf("HTTP calls = %d, want 1", len(doer.calls))
				}
				request := doer.calls[0]
				wantEndpoint := "http://internal.test/overlay-studio/" + overlayEncodeURIComponent(expectedChannel) + "/queue"
				if request.method != http.MethodPost || request.endpoint != wantEndpoint {
					t.Fatalf("request = %s %s, want POST %s", request.method, request.endpoint, wantEndpoint)
				}
				if request.header.Get("Content-Type") != "application/json" {
					t.Fatalf("Content-Type = %q", request.header.Get("Content-Type"))
				}
				if request.header.Get("Authorization") != "Bearer token-ñ😀" {
					t.Fatalf("Authorization = %q", request.header.Get("Authorization"))
				}
				wantBody := `{"action":"` + action + `","platform":"` + scope + `"}`
				if string(request.body) != wantBody {
					t.Fatalf("body = %q, want %q", string(request.body), wantBody)
				}
				if !request.hasDeadline || request.timeoutRemaining <= 0 || request.timeoutRemaining > 10*time.Second {
					t.Fatalf("deadline = present:%v remaining:%s", request.hasDeadline, request.timeoutRemaining)
				}
			})
		}
	}
}

func TestOverlayProviderErrors(t *testing.T) {
	cases := []struct {
		name           string
		origin         string
		broadcaster    string
		lookup         *overlayFakeOwnerLookup
		twitch         *overlayFakeTwitch
		doer           *overlayFakeDoer
		nilHTTP        bool
		want           string
		wantTokenCalls int
		wantHTTPCalls  int
	}{
		{
			name:        "owner missing",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: false},
			want:        "Error: Overlay owner account unavailable",
		},
		{
			name:        "owner lookup failure",
			origin:      "kick",
			broadcaster: "kick-canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked", err: errors.New("mongo caída ñ😀")},
			want:        "Error: Overlay controls are temporarily unavailable",
		},
		{
			name:        "kick without linked twitch account",
			origin:      "kick",
			broadcaster: "kick-canal-ñ😀",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: ""},
			want:        "Error: No linked Global Overlay Studio account",
		},
		{
			name:        "twitch empty broadcaster",
			origin:      "twitch",
			broadcaster: "",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			want:        "Error: No linked Global Overlay Studio account",
		},
		{
			name:           "missing token",
			origin:         "twitch",
			broadcaster:    "canal",
			lookup:         &overlayFakeOwnerLookup{found: true, linked: "linked"},
			twitch:         &overlayFakeTwitch{token: ""},
			want:           "Error: Reconnect the overlay owner’s account in the dashboard",
			wantTokenCalls: 1,
		},
		{
			name:           "token provider error maps like baseline null",
			origin:         "kick",
			broadcaster:    "kick-canal",
			lookup:         &overlayFakeOwnerLookup{found: true, linked: "linked"},
			twitch:         &overlayFakeTwitch{err: errors.New("cache caída ñ😀")},
			want:           "Error: Reconnect the overlay owner’s account in the dashboard",
			wantTokenCalls: 1,
		},
		{
			name:           "missing HTTP adapter",
			origin:         "twitch",
			broadcaster:    "canal",
			lookup:         &overlayFakeOwnerLookup{found: true, linked: "linked"},
			nilHTTP:        true,
			want:           "Error: Overlay controls are temporarily unavailable",
			wantTokenCalls: 1,
		},
		{
			name:        "transport error",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return nil, errors.New("red caída ñ😀")
			}},
			want:           "Error: Overlay controls are temporarily unavailable",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "nil response",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return nil, nil
			}},
			want:           "Error: Overlay controls are temporarily unavailable",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "body read error",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(overlayFailingReader{})}, nil
			}},
			want:           "Error: Overlay controls are temporarily unavailable",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "invalid JSON",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return overlayResponse(200, "not json"), nil
			}},
			want:           "Error: Overlay controls are temporarily unavailable",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "empty response body",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return overlayResponse(200, ""), nil
			}},
			want:           "Error: Overlay controls are temporarily unavailable",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "null response body",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return overlayResponse(200, "null"), nil
			}},
			want:           "Error: Overlay controls are temporarily unavailable",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "non-ok UTF-8 message",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return overlayResponse(503, `{"message":"Cola no disponible ñ😀"}`), nil
			}},
			want:           "Error: Cola no disponible ñ😀",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "non-ok missing message fallback",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return overlayResponse(400, `{}`), nil
			}},
			want:           "Error: Overlay control failed",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "non-ok empty message fallback",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return overlayResponse(403, `{"message":""}`), nil
			}},
			want:           "Error: Overlay control failed",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "non-ok null message fallback",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return overlayResponse(400, `{"message":null}`), nil
			}},
			want:           "Error: Overlay control failed",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "non-ok zero message fallback",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return overlayResponse(400, `{"message":0}`), nil
			}},
			want:           "Error: Overlay control failed",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "non-ok truthy message stringifies empty",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return overlayResponse(400, `{"message":[]}`), nil
			}},
			want:           "Error: ",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "non-ok array body fallback",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return overlayResponse(500, `[]`), nil
			}},
			want:           "Error: Overlay control failed",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "non-ok string body fallback",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return overlayResponse(500, `"oops"`), nil
			}},
			want:           "Error: Overlay control failed",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
		{
			name:        "non-2xx success range message ignored",
			origin:      "twitch",
			broadcaster: "canal",
			lookup:      &overlayFakeOwnerLookup{found: true, linked: "linked"},
			doer: &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
				return overlayResponse(201, `{"message":"ignored"}`), nil
			}},
			want:           "",
			wantTokenCalls: 1,
			wantHTTPCalls:  1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lookup := tc.lookup
			if lookup == nil {
				lookup = &overlayFakeOwnerLookup{found: true, linked: "linked"}
			}
			twitch := tc.twitch
			if twitch == nil {
				twitch = &overlayFakeTwitch{token: "token-abc"}
			}
			doer := tc.doer
			if doer == nil {
				doer = &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
					return overlayResponse(200, `{}`), nil
				}}
			}
			env := &platform.Env{
				Vars:   platform.MapVars{"INTERNAL_API_URL": "http://internal.test"},
				Twitch: twitch,
				HTTP:   doer,
			}
			if tc.nilHTTP {
				env = &platform.Env{Vars: platform.MapVars{"INTERNAL_API_URL": "http://internal.test"}, Twitch: twitch}
			}
			registry := overlayTestRegistry(t, lookup.lookup)
			call := &ast.Call{Env: env, Context: overlayTestContext(tc.origin, tc.broadcaster, 7, true)}
			got := overlayCallHandler(t, registry, "overlay.skip", call, nil)
			if got != tc.want {
				t.Fatalf("result = %q, want %q", got, tc.want)
			}
			if len(twitch.calls) != tc.wantTokenCalls {
				t.Fatalf("token calls = %d, want %d", len(twitch.calls), tc.wantTokenCalls)
			}
			if len(doer.calls) != tc.wantHTTPCalls {
				t.Fatalf("HTTP calls = %d, want %d", len(doer.calls), tc.wantHTTPCalls)
			}
		})
	}
}

func TestOverlayResponseBodyIsClosed(t *testing.T) {
	body := &overlayTrackingBody{reader: strings.NewReader("{}")}
	doer := &overlayFakeDoer{handler: func(context.Context, *http.Request, []byte) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: body}, nil
	}}
	twitch := &overlayFakeTwitch{token: "token"}
	env := &platform.Env{
		Vars:   platform.MapVars{"INTERNAL_API_URL": "http://internal.test"},
		Twitch: twitch,
		HTTP:   doer,
	}
	lookup := &overlayFakeOwnerLookup{found: true, linked: "linked"}
	registry := overlayTestRegistry(t, lookup.lookup)
	call := &ast.Call{Env: env, Context: overlayTestContext("twitch", "channel", 7, true)}
	if got := overlayCallHandler(t, registry, "overlay.clear.twitch", call, nil); got != "" {
		t.Fatalf("result = %q", got)
	}
	if !body.closed {
		t.Fatal("response body was not closed")
	}
}

func TestOverlayBaseURLEnvFallback(t *testing.T) {
	cases := []struct {
		name string
		vars map[string]string
		want string
	}{
		{"internal explicit", map[string]string{"INTERNAL_API_URL": "http://custom:3100", "NODE_ENV": "production", "ENVIRONMENT": "production"}, "http://custom:3100"},
		{"node production", map[string]string{"NODE_ENV": "production", "ENVIRONMENT": "dev"}, "http://dima-server:3000"},
		{"node production wins", map[string]string{"NODE_ENV": "production", "ENVIRONMENT": "production"}, "http://dima-server:3000"},
		{"environment production", map[string]string{"ENVIRONMENT": "production"}, "https://api.domdimabot.com"},
		{"empty internal falls back", map[string]string{"INTERNAL_API_URL": "", "ENVIRONMENT": "production"}, "https://api.domdimabot.com"},
		{"local default", map[string]string{}, "http://localhost:3000"},
		{"dev fallback", map[string]string{"ENVIRONMENT": "dev"}, "http://localhost:3000"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := &platform.Env{Vars: platform.MapVars(tc.vars)}
			if got := overlayBaseURL(env); got != tc.want {
				t.Fatalf("overlayBaseURL = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOverlayEncodeURIComponentUTF8(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"abcXYZ019-_.!~*'()", "abcXYZ019-_.!~*'()"},
		{"a b", "a%20b"},
		{"canal-ñ😀", "canal-%C3%B1%F0%9F%98%80"},
		{"中", "%E4%B8%AD"},
		{"/?&=+$#,", "%2F%3F%26%3D%2B%24%23%2C"},
		{"%", "%25"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := overlayEncodeURIComponent(tc.input); got != tc.want {
			t.Fatalf("overlayEncodeURIComponent(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestOverlayOwnerLookupProviderErrors(t *testing.T) {
	if found, linked, err := overlayFindLinkedOwner(context.Background(), nil, "twitch", "channel"); err == nil || found || linked != "" {
		t.Fatalf("nil env lookup = %v %q %v", found, linked, err)
	}
	if found, linked, err := overlayFindLinkedOwner(context.Background(), &platform.Env{}, "twitch", "canal-ñ😀"); err == nil || found || linked != "" {
		t.Fatalf("missing mongo lookup = %v %q %v", found, linked, err)
	}
}

func TestOverlayAccountTokenProviderAndFallback(t *testing.T) {
	provider := &overlayFakeTwitch{token: "token-ñ😀"}
	token, err := overlayAccountToken(context.Background(), &platform.Env{Twitch: provider}, "canal-ñ😀")
	if err != nil || token != "token-ñ😀" {
		t.Fatalf("provider token = %q, %v", token, err)
	}
	if len(provider.calls) != 1 || provider.calls[0] != (overlayTokenCall{id: "canal-ñ😀", accountType: "twitch"}) {
		t.Fatalf("provider calls = %#v", provider.calls)
	}

	providerErr := errors.New("falló ñ😀")
	failing := &overlayFakeTwitch{err: providerErr}
	token, err = overlayAccountToken(context.Background(), &platform.Env{Twitch: failing}, "canal")
	if token != "" || !errors.Is(err, providerErr) {
		t.Fatalf("provider error = %q, %v", token, err)
	}

	fallbackEnv := &platform.Env{Twitch: overlayHelixOnlyTwitch{}}
	token, err = overlayAccountToken(context.Background(), fallbackEnv, "canal-ñ😀")
	if token != "" || err == nil {
		t.Fatalf("fallback without cache = %q, %v", token, err)
	}

	fallbackNilEnv := &platform.Env{Vars: platform.MapVars{}}
	token, err = overlayAccountToken(context.Background(), fallbackNilEnv, "canal")
	if token != "" || err == nil {
		t.Fatalf("fallback nil twitch = %q, %v", token, err)
	}
}
