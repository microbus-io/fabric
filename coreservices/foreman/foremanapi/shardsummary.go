package foremanapi

import (
	"github.com/microbus-io/dwarf/engine"
)

// ShardSummary is the health of one database shard, returned by ShardInfo: whether it answers, and how fast.
type ShardSummary = engine.ShardSummary
