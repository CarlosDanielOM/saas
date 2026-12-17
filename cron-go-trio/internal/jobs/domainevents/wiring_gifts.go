package domainevents

import "dimacron/internal/gifts"

func init() {
	Bind("polar-gifts-v1", gifts.Gifts)
}
