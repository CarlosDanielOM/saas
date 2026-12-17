package domainevents

import "dimacron/internal/goals"

func init() {
	Bind("channel-goals-v1", goals.Channel)
	Bind("goal-custom-contributions-v1", goals.Custom)
}
