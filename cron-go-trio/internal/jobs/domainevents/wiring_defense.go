package domainevents

import "dimacron/internal/defense"

func init() {
	Bind("follow-defense-v1", defense.Defense)
}
