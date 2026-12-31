package foremanapi

import (
	"github.com/microbus-io/dwarf/workflow"
)

// Interrupt is a question that a flow waits on, as Interrupts returns it. To answer it, pass its FlowKey and its Name to
// Resume.
type Interrupt = workflow.Interrupt
