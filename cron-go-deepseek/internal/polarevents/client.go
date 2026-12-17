// Package polarevents implements the concrete Polar billing-event
// dependencies declared by internal/domain: owner resolution, fresh Polar
// customer-state/grace entitlement lookup, guarded Mongo plan and credit
// projections with cache fencing, usage-retention updates and idempotent paid
// order rewards.
//
// New performs no I/O. Mongo, cache, HTTP and Polar configuration resolve
// lazily through the injected platform.Env on each call.
package polarevents

import (
	"context"
	"time"

	"dimacron/internal/domain"
	"dimacron/internal/platform"
)

var _ domain.PolarBillingDeps = (*Client)(nil)

// Client is the concrete implementation of domain.PolarBillingDeps.
type Client struct {
	env *platform.Env

	// Test seams; production leaves these nil and resolves concrete adapters
	// from env lazily. They are unexported so the public surface stays New(env).
	planStoreImpl   planStore
	rewardStoreImpl rewardStore
	apiImpl         polarAPI
	retentionImpl   func(ctx context.Context, channelIDs []string, planTier string) error
}

// New returns a lazy Polar events client bound to env.
func New(env *platform.Env) *Client {
	if env == nil {
		env = &platform.Env{}
	}
	return &Client{env: env}
}

func (c *Client) vars() platform.Vars {
	if c != nil && c.env != nil && c.env.Vars != nil {
		return c.env.Vars
	}
	return platform.OSVars{}
}

func (c *Client) clock() platform.Clock {
	if c != nil && c.env != nil && c.env.Clock != nil {
		return c.env.Clock
	}
	return platform.RealClock{}
}

// Now returns the current instant with JavaScript Date millisecond precision.
func (c *Client) Now() time.Time {
	return c.clock().Now().UTC().Truncate(time.Millisecond)
}

func (c *Client) plans() planStore {
	if c != nil && c.planStoreImpl != nil {
		return c.planStoreImpl
	}
	return newMongoPlanStore(c.env)
}

func (c *Client) rewards() rewardStore {
	if c != nil && c.rewardStoreImpl != nil {
		return c.rewardStoreImpl
	}
	return newMongoRewardStore(c.env)
}

func (c *Client) api() polarAPI {
	if c != nil && c.apiImpl != nil {
		return c.apiImpl
	}
	return newPolarAPI(c.env)
}
