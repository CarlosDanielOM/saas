package domainevents

import "dimacron/internal/raids"

func init() {
	Bind("raid-history-v1", raids.History)
}
