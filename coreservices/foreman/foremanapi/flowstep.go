package foremanapi

import (
	"github.com/microbus-io/dwarf/workflow"
)

// FlowStep is a single execution step of a flow, as History and Step return it. Each of the two leaves some fields empty.
type FlowStep = workflow.FlowStep
