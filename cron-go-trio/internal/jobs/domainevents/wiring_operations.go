package domainevents

import "dimacron/internal/operations"

func init() { Bind("stream-operations-v1", operations.Operations) }
