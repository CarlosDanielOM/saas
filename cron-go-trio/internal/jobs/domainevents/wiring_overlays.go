package domainevents

import "dimacron/internal/overlays"

func init() { Bind("overlay-interactions-v1", overlays.Interactions) }
