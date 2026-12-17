package functions

import (
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
)

func registerFollowage(r *ast.Registry, d Deps) error {
	return twitchRegister(r, followageCatalog, func(c *ast.Call) (ast.Value, error) {
		ec := c.Exec
		var login string
		for _, v := range []any{arg(c, 0), ec.Argument, ec.EventData["chatter_user_name"], ec.EventData["chatter_user_login"], ec.ExtraContext["userName"], ec.ExtraContext["userLogin"], ec.UserDisplayName, ec.UserLogin} {
			if argumentTruthy(v) {
				login = ast.Lower(ast.JSString(v))
				break
			}
		}
		if login == "" {
			return "", nil
		}
		uid := doc.String(twitchUser(c, d, login), "id")
		if uid == "" {
			return "", nil
		}
		account, err := d.Twitch.Account(c.Ctx, ec.BroadcasterID)
		if err != nil || account == nil {
			return "", nil
		}
		resp, err := d.Twitch.HelixStreamer(c.Ctx, ec.BroadcasterID, twitch.Request{Path: "channels/followers", Worker: "ast_parser", Operation: "followage_function", Context: core.Fields{"userId": uid}, Query: url.Values{"broadcaster_id": {ec.BroadcasterID}, "user_id": {uid}}})
		if err != nil {
			return "", nil
		}
		row := twitchDecode(resp).first()
		if row == nil {
			return "", nil
		}
		date, ok := doc.ParseISO(doc.String(row, "followed_at"))
		if !ok {
			return "NaN hours", nil
		}
		return followageText(date, d.Env.Clock.Now()), nil
	})
}

// The chat command treats every month as 30.5 days.
func followageText(followed, now time.Time) string {
	h := math.Floor(float64(now.UnixMilli()-followed.UnixMilli()) / 3600000)
	days := math.Floor(h / 24)
	months := math.Floor(days / 30.5)
	parts := []string{}
	for i, n := range []float64{math.Floor(months / 12), math.Mod(months, 12), math.Floor(math.Mod(days, 30.5)), math.Mod(h, 24)} {
		if n > 0 || i == 3 {
			parts = append(parts, fmt.Sprintf("%d %s", int(n), []string{"years", "months", "days", "hours"}[i]))
		}
	}
	return strings.Join(parts, ", ")
}
