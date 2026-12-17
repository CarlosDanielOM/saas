package followledger

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type fakeDirectory struct {
	account       *twitch.Account
	accountErr    error
	token         string
	tokenErr      error
	refreshCalls  int
	refreshErr    error
	accountCalls  []string
	tokenCalls    []string
	tokenRejected []string
}

func (d *fakeDirectory) Helix(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
	return platform.HelixResponse{}, errors.New("unexpected helix call")
}

func (d *fakeDirectory) GetTwitchAccountsFromDB(context.Context) ([]twitch.Account, error) {
	d.refreshCalls++
	return nil, d.refreshErr
}

func (d *fakeDirectory) GetTwitchAccountByID(_ context.Context, id string) (*twitch.Account, error) {
	d.accountCalls = append(d.accountCalls, id)
	return d.account, d.accountErr
}

func (d *fakeDirectory) GetAccountTokenByID(_ context.Context, id, accountType, rejectedAccessToken string) (string, error) {
	d.tokenCalls = append(d.tokenCalls, id+"|"+accountType)
	d.tokenRejected = append(d.tokenRejected, rejectedAccessToken)
	return d.token, d.tokenErr
}

func TestAccountSyncStoreResolveStreamer(t *testing.T) {
	ctx := context.Background()
	t.Run("missing account and empty id", func(t *testing.T) {
		dir := &fakeDirectory{}
		st := &accountSyncStore{accounts: dir}
		streamer, err := st.ResolveStreamer(ctx, "ch")
		if err != nil || streamer.Exists {
			t.Fatalf("streamer=%+v err=%v", streamer, err)
		}
		dir.account = &twitch.Account{}
		streamer, err = st.ResolveStreamer(ctx, "ch")
		if err != nil || streamer.Exists {
			t.Fatalf("empty id streamer=%+v err=%v", streamer, err)
		}
		if len(dir.tokenCalls) != 0 {
			t.Fatalf("token lookup happened: %v", dir.tokenCalls)
		}
	})
	t.Run("denied permissions skip token lookup", func(t *testing.T) {
		dir := &fakeDirectory{account: &twitch.Account{ID: "ch-ñ", Name: "  Nombre 世界  ", HasPermissions: "false"}}
		st := &accountSyncStore{accounts: dir}
		streamer, err := st.ResolveStreamer(ctx, " ch-ñ ")
		if err != nil || !streamer.Exists || streamer.Login != "Nombre 世界" || streamer.HasPermissions || streamer.TokenUnavailable {
			t.Fatalf("streamer=%+v err=%v", streamer, err)
		}
		if len(dir.tokenCalls) != 0 {
			t.Fatalf("token lookup happened: %v", dir.tokenCalls)
		}
	})
	t.Run("valid token", func(t *testing.T) {
		dir := &fakeDirectory{
			account: &twitch.Account{ID: "ch", Name: " login ", HasPermissions: "true"},
			token:   "tok",
		}
		st := &accountSyncStore{accounts: dir}
		streamer, err := st.ResolveStreamer(ctx, "ch")
		if err != nil || !streamer.Exists || streamer.Login != "login" || !streamer.HasPermissions || streamer.TokenUnavailable {
			t.Fatalf("streamer=%+v err=%v", streamer, err)
		}
		if len(dir.tokenCalls) != 1 || dir.tokenCalls[0] != "ch|twitch" || dir.tokenRejected[0] != "" {
			t.Fatalf("token calls = %v rejected=%v", dir.tokenCalls, dir.tokenRejected)
		}
	})
	t.Run("empty or failed token marks unavailable", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			token string
			err   error
		}{
			{"empty", "", nil},
			{"error", "", errors.New("refresh failed")},
		} {
			dir := &fakeDirectory{
				account:  &twitch.Account{ID: "ch", Name: "login", HasPermissions: "true"},
				token:    tc.token,
				tokenErr: tc.err,
			}
			st := &accountSyncStore{accounts: dir}
			streamer, err := st.ResolveStreamer(ctx, "ch")
			if err != nil || !streamer.Exists || !streamer.HasPermissions || !streamer.TokenUnavailable {
				t.Fatalf("%s streamer=%+v err=%v", tc.name, streamer, err)
			}
		}
	})
	t.Run("account lookup errors are swallowed unless canceled", func(t *testing.T) {
		dir := &fakeDirectory{accountErr: errors.New("cache down")}
		st := &accountSyncStore{accounts: dir}
		streamer, err := st.ResolveStreamer(ctx, "ch")
		if err != nil || streamer.Exists {
			t.Fatalf("streamer=%+v err=%v", streamer, err)
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		dir.accountErr = context.Canceled
		if _, err := st.ResolveStreamer(canceled, "ch"); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled err = %v", err)
		}
	})
	t.Run("fallback without directory uses mongo store nil check", func(t *testing.T) {
		dir := &fakeDirectory{
			refreshErr: errors.New("ignored"),
		}
		st := &store{env: &platform.Env{Twitch: dir}}
		st.RefreshAccounts(ctx)
		if dir.refreshCalls != 1 {
			t.Fatalf("refresh calls = %d", dir.refreshCalls)
		}
		noDirectory := &store{env: &platform.Env{}}
		noDirectory.RefreshAccounts(ctx)
	})
}
