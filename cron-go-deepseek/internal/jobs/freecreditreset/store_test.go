package freecreditreset

import (
	"context"
	"errors"
	"reflect"
	"testing"

	polarintegration "dimacron/internal/integrations/polar"
	"dimacron/internal/platform"
)

// The store's narrow adapter must match the shared Polar integration client
// used by platform.Env.Polar, including its exact AIGrant signature.
var (
	_ grantAIUsageClient = (*polarintegration.Client)(nil)
	_ platform.Polar     = (*polarintegration.Client)(nil)
	_ grantAIUsageClient = (*fakeGrantPolar)(nil)
	_ platform.Polar     = (*fakeGrantPolar)(nil)
	_ platform.Polar     = (*fakePolarWithoutGrant)(nil)
)

type fakeGrantPolar struct {
	grants   []polarintegration.AIGrant
	delivery platform.Delivery
	err      error
}

func (f *fakeGrantPolar) SendAIUsage(context.Context, platform.AIUsage) (platform.Delivery, error) {
	return platform.Delivery{}, nil
}

func (f *fakeGrantPolar) FlushAIUsage(context.Context, string) (platform.Delivery, error) {
	return platform.Delivery{}, nil
}

func (f *fakeGrantPolar) RetentionTier(context.Context, string) (string, error) {
	return "free", nil
}

func (f *fakeGrantPolar) GrantAIUsage(_ context.Context, grant polarintegration.AIGrant) (platform.Delivery, error) {
	f.grants = append(f.grants, grant)
	return f.delivery, f.err
}

type fakePolarWithoutGrant struct{}

func (*fakePolarWithoutGrant) SendAIUsage(context.Context, platform.AIUsage) (platform.Delivery, error) {
	return platform.Delivery{}, nil
}

func (*fakePolarWithoutGrant) FlushAIUsage(context.Context, string) (platform.Delivery, error) {
	return platform.Delivery{}, nil
}

func (*fakePolarWithoutGrant) RetentionTier(context.Context, string) (string, error) {
	return "free", nil
}

func TestStoreGrantCreditsForwardsIntegrationGrant(t *testing.T) {
	request := GrantRequest{
		CustomerID: "customer-ñandú-😀",
		ChannelID:  "channel-ü",
		Credits:    12_345,
		Reason:     "free_monthly_credit_reset",
		ExternalID: "free-credit-reset-user-ñandú-😀-2026-09-07",
		Source:     "free_credit_reset_worker",
		AdminLogin: "free-credit-reset-worker",
	}
	fake := &fakeGrantPolar{delivery: platform.Delivery{Recorded: true}}
	st := &store{env: &platform.Env{Polar: fake}}

	if result := st.GrantCredits(context.Background(), request); result.Error {
		t.Fatalf("GrantCredits failed: %+v", result)
	}
	want := polarintegration.AIGrant{
		CustomerID: request.CustomerID,
		ChannelID:  request.ChannelID,
		Credits:    request.Credits,
		Reason:     request.Reason,
		ExternalID: request.ExternalID,
		AdminLogin: request.AdminLogin,
		Source:     request.Source,
	}
	if len(fake.grants) != 1 || !reflect.DeepEqual(fake.grants[0], want) {
		t.Fatalf("grants = %+v, want %+v", fake.grants, want)
	}
}

func TestStoreGrantCreditsReportsIntegrationOutcomes(t *testing.T) {
	request := GrantRequest{CustomerID: "customer", Credits: 5000}
	cases := []struct {
		name     string
		delivery platform.Delivery
		err      error
		want     GrantResult
	}{
		{
			name:     "incomplete delivery message",
			delivery: platform.Delivery{Message: "PolarSH grant credits ingest incomplete"},
			want:     GrantResult{Error: true, Message: "PolarSH grant credits ingest incomplete"},
		},
		{
			name:     "incomplete delivery without message uses fallback",
			delivery: platform.Delivery{},
			want:     GrantResult{Error: true, Message: "PolarSH grant credits ingest incomplete"},
		},
		{
			name: "transport error",
			err:  errors.New("Polar API error 503: fixture outage"),
			want: GrantResult{Error: true, Message: "Polar API error 503: fixture outage"},
		},
		{
			name:     "recorded with queued flag still succeeds",
			delivery: platform.Delivery{Recorded: true, Queued: true},
			want:     GrantResult{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeGrantPolar{delivery: tc.delivery, err: tc.err}
			st := &store{env: &platform.Env{Polar: fake}}
			if got := st.GrantCredits(context.Background(), request); got != tc.want {
				t.Fatalf("GrantCredits = %+v, want %+v", got, tc.want)
			}
			if len(fake.grants) != 1 || fake.grants[0].Credits != request.Credits {
				t.Fatalf("grants = %+v", fake.grants)
			}
		})
	}
}

func TestStoreGrantCreditsValidatesClientAndUsesIntegrationValidation(t *testing.T) {
	request := GrantRequest{CustomerID: "customer", Credits: 5000}
	if got := (&store{}).GrantCredits(context.Background(), request); got != (GrantResult{Error: true, Message: "Polar client is not configured"}) {
		t.Fatalf("missing client = %+v", got)
	}
	noGrant := &store{env: &platform.Env{Polar: &fakePolarWithoutGrant{}}}
	if got := noGrant.GrantCredits(context.Background(), request); got != (GrantResult{Error: true, Message: "Polar grant client is not configured"}) {
		t.Fatalf("client without grant = %+v", got)
	}
	integration := &store{env: &platform.Env{Polar: polarintegration.New(&platform.Env{})}}
	missingCustomer := GrantRequest{Credits: 10}
	if got := integration.GrantCredits(context.Background(), missingCustomer); got != (GrantResult{Error: true, Message: "customerId is required"}) {
		t.Fatalf("missing customer = %+v", got)
	}
	zeroCredits := GrantRequest{CustomerID: "c", Credits: 0}
	if got := integration.GrantCredits(context.Background(), zeroCredits); got != (GrantResult{Error: true, Message: "credits must be a positive number"}) {
		t.Fatalf("zero credits = %+v", got)
	}
}
