package ledger

import (
	"context"

	"dimacron/internal/integrations/twitch"
)

// AccountDirectory is the optional Twitch account/token surface implemented by
// the shared *twitch.Client and used when present in platform.Env.Twitch.
type AccountDirectory interface {
	GetTwitchAccountsFromDB(ctx context.Context) ([]twitch.Account, error)
	GetTwitchAccountByID(ctx context.Context, id string) (*twitch.Account, error)
	GetAccountTokenByID(ctx context.Context, id, accountType, rejectedAccessToken string) (string, error)
}
