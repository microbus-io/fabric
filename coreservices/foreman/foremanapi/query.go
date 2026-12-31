package foremanapi

import (
	"github.com/microbus-io/dwarf/workflow"
)

// Query holds the filters, the time window and the limit of ListOpen, ListRecentlyClosed, ListClosed and Purge. Limit is
// required by all of them, and FromTime and ToTime by ListClosed and Purge.
type Query = workflow.Query
