package activity

import (
	"context"
	"net/http"

	"dimacron/internal/twitch"
)

// appHelix adapts the shared Twitch client to Helix: getTwitchAppHeader and
// getTwitchHelixUrl.
type appHelix struct{ client *twitch.Client }

// AppHelix is the shared Twitch client's app-token Helix access. No I/O
// until a method runs.
func AppHelix(client *twitch.Client) Helix { return appHelix{client: client} }

func (h appHelix) AppHeaders(ctx context.Context) (http.Header, error) {
	cred, err := h.client.AppCredential(ctx)
	if err != nil {
		return nil, err
	}
	return cred.Header(), nil
}

func (appHelix) HelixURL(endpoint, rawQuery string) string {
	return twitch.Request{Path: endpoint, RawQuery: rawQuery}.URL(twitch.HelixBaseURL)
}
