package domainevents

import "dimacron/internal/polar"

func init() {
	Bind("polar-plan-v1", polar.Plan)
	Bind("polar-credits-v1", polar.Credits)
	Bind("polar-rewards-v1", polar.Rewards)
}
