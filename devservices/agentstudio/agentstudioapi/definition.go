package agentstudioapi

import (
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "agentstudio.dev"

// Name is the decorative PascalCase name of the microservice.
const Name = "AgentStudio"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 23

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `AgentStudio is a developer console for running workflows and inspecting their flows. It starts only in the LOCAL and TESTING deployments.`

/*
ListFlows renders an HTML page with two tabs of flows: the open flows, and the flows closed within a window of 8 hours
to 30 days. Each tab lists at most 500 flows. The workflow argument limits both to the flows of one workflow URL.
*/
var ListFlows = define.Web{ // MARKER: ListFlows
	Name: "ListFlows",
	Host: Hostname, Method: "ANY", Route: "/flows",
}

/*
FlowDetail renders an HTML page with the details, DAG diagram, step log, input and output of a flow, and updates it while
the flow is open. The page has the actions that apply to the flow: resume, cancel, terminate, continue or fork.
*/
var FlowDetail = define.Web{ // MARKER: FlowDetail
	Name: "FlowDetail",
	Host: Hostname, Method: "ANY", Route: "/flows/{flowKey}",
}

/*
StepDetail renders an HTML page with the details of one execution step, such as its input, output and error. The page
shows the duration and the subgraph of the step, and offers to fork the flow, only if the flow argument names its flow.
*/
var StepDetail = define.Web{ // MARKER: StepDetail
	Name: "StepDetail",
	Host: Hostname, Method: "ANY", Route: "/steps/{stepKey}",
}

/*
ListWorkflows renders an HTML page with the workflows of the microservices that are running, other than those whose
required claims the user does not satisfy.
*/
var ListWorkflows = define.Web{ // MARKER: ListWorkflows
	Name: "ListWorkflows",
	Host: Hostname, Method: "ANY", Route: "/workflows",
}

/*
WorkflowDetail renders an HTML page with the graph of a workflow, from which the workflow can be run. The path argument
is the URL of the workflow without its https:// prefix.
*/
var WorkflowDetail = define.Web{ // MARKER: WorkflowDetail
	Name: "WorkflowDetail",
	Host: Hostname, Method: "ANY", Route: "/workflows/{workflowURL...}",
}

/*
RunWorkflow renders a form that runs the workflow whose URL is in the workflow argument, with an initial state in JSON or
YAML, and then redirects to the page of the new flow.
*/
var RunWorkflow = define.Web{ // MARKER: RunWorkflow
	Name: "RunWorkflow",
	Host: Hostname, Method: "ANY", Route: "/run-workflow",
}

/*
ContinueFlow renders a form that continues the completed flow whose key is in the flow argument, with additional state in
JSON or YAML, and then redirects to the page of the new flow.
*/
var ContinueFlow = define.Web{ // MARKER: ContinueFlow
	Name: "ContinueFlow",
	Host: Hostname, Method: "ANY", Route: "/continue-flow",
}

/*
ResumeFlow renders a form that answers one of the interrupts that the flow whose key is in the flow argument waits on, with
a resume payload in JSON or YAML, and then redirects to the page of the flow. The interrupts of its subgraphs are among
them.
*/
var ResumeFlow = define.Web{ // MARKER: ResumeFlow
	Name: "ResumeFlow",
	Host: Hostname, Method: "ANY", Route: "/resume-flow",
}

/*
ForkFromStep renders a form that forks a closed flow from the step whose key is in the step argument, with optional state
overrides in JSON or YAML, and then redirects to the page of the new flow.
*/
var ForkFromStep = define.Web{ // MARKER: ForkFromStep
	Name: "ForkFromStep",
	Host: Hostname, Method: "ANY", Route: "/fork-from-step",
}

/*
PollFlow tells the page of FlowDetail when to redraw. It responds in JSON as soon as the flow in the flow argument differs
from the fingerprint in the since argument or is closed, or after about 15 seconds.
*/
var PollFlow = define.Web{ // MARKER: PollFlow
	Name: "PollFlow",
	Host: Hostname, Method: "GET", Route: "/poll-flow",
}

/*
TaskDetail renders an HTML page with the URL and description of a task of a workflow. The workflow argument is the URL of
the workflow, and the task argument is the name of the task in its graph.
*/
var TaskDetail = define.Web{ // MARKER: TaskDetail
	Name: "TaskDetail",
	Host: Hostname, Method: "ANY", Route: "/task-detail",
}

/*
Dashboard renders an HTML page with charts of the flows of the last 8 or 24 hours: their statuses, their errors, and
how often and how long their tasks ran.
*/
var Dashboard = define.Web{ // MARKER: Dashboard
	Name: "Dashboard",
	Host: Hostname, Method: "ANY", Route: "/dashboard",
}

// Assets serves the CSS and JavaScript of the pages, at /bespa/ of the HTTP ingress.
var Assets = define.Web{ // MARKER: Assets
	Name: "Assets",
	Host: Hostname, Method: "GET", Route: "//bespa/{path...}",
}
