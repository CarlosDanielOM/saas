package commands

import (
	"context"
	"errors"
	"net/url"
	"regexp"

	"dimacron/internal/ast"
	"dimacron/internal/twitch"
)

var viewerID = regexp.MustCompile("^[1-9][0-9]{0,29}$")

func (c *Client) LookupViewer(ctx context.Context, login string) (ast.Viewer, bool, error) {
	credential, err := c.twitch.AppCredential(ctx)
	if err != nil {
		return ast.Viewer{}, false, errors.New("AST viewer lookup unavailable")
	}
	response, err := c.twitch.Helix(ctx, credential, twitch.Request{Path: "users", Query: url.Values{"login": {login}}, Operation: "getTwitchUserByLogin"})
	if err != nil {
		return ast.Viewer{}, false, errors.New("AST viewer lookup unavailable")
	}
	return parseViewer(response, login)
}

func parseViewer(response *twitch.Response, login string) (ast.Viewer, bool, error) {
	var result struct {
		Data  []ast.Viewer
		Error string
	}
	if !response.OK() {
		return ast.Viewer{}, false, nil
	}
	if err := response.Decode(&result); err != nil {
		return ast.Viewer{}, false, err
	}
	if result.Error != "" || len(result.Data) == 0 {
		return ast.Viewer{}, false, nil
	}
	v := result.Data[0]
	if ast.Lower(v.Login) != login || !viewerID.MatchString(v.ID) {
		return ast.Viewer{}, false, nil
	}
	return v, true, nil
}
