package ast

import (
	"context"
	"errors"
	"net/url"
	"testing"

	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type accountLookupTwitch struct {
	account *twitchint.Account
	err     error
	calls   []string
}

func (f *accountLookupTwitch) Helix(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
	return platform.HelixResponse{}, errors.New("unexpected helix call")
}

func (f *accountLookupTwitch) GetTwitchAccountByID(ctx context.Context, id string) (*twitchint.Account, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.calls = append(f.calls, id)
	if f.err != nil {
		return nil, f.err
	}
	return f.account, nil
}

func TestDefaultAccountLookupUsesSharedTwitchAccountLookup(t *testing.T) {
	fake := &accountLookupTwitch{account: &twitchint.Account{
		ID:       "42",
		Name:     "Canal ñandú😀",
		PlanTier: "premium",
	}}
	lookup := NewDefaultAccountLookup(&platform.Env{Twitch: fake})
	account, err := lookup.GetTwitchAccount(context.Background(), "42")
	if err != nil {
		t.Fatalf("GetTwitchAccount error = %v", err)
	}
	if account == nil || account.ID != "42" || account.Name != "Canal ñandú😀" || account.PlanTier != PlanPremium {
		t.Fatalf("account = %#v", account)
	}
	if len(fake.calls) != 1 || fake.calls[0] != "42" {
		t.Fatalf("lookup calls = %#v", fake.calls)
	}

	fake.account.PlanTier = " PRO "
	account, err = lookup.GetTwitchAccount(context.Background(), "42")
	if err != nil || account == nil || account.PlanTier != PlanPro {
		t.Fatalf("normalized account = %#v, %v", account, err)
	}

	// Missing accounts and lookup failures match getTwitchAccountById: null.
	fake.account = nil
	account, err = lookup.GetTwitchAccount(context.Background(), "missing")
	if err != nil || account != nil {
		t.Fatalf("missing account = %#v, %v", account, err)
	}
	fake.err = errors.New("mongo down")
	account, err = lookup.GetTwitchAccount(context.Background(), "43")
	if err != nil || account != nil {
		t.Fatalf("lookup failure = %#v, %v", account, err)
	}
	before := len(fake.calls)
	if account, err = lookup.GetTwitchAccount(context.Background(), ""); err != nil || account != nil {
		t.Fatalf("empty channel = %#v, %v", account, err)
	}
	if len(fake.calls) != before {
		t.Fatalf("empty channel called lookup: %#v", fake.calls)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if account, err = lookup.GetTwitchAccount(canceled, "42"); !errors.Is(err, context.Canceled) || account != nil {
		t.Fatalf("canceled lookup = %#v, %v", account, err)
	}
	if account, err = NewDefaultAccountLookup(nil).GetTwitchAccount(context.Background(), "42"); err != nil || account != nil {
		t.Fatalf("nil env lookup = %#v, %v", account, err)
	}
}
