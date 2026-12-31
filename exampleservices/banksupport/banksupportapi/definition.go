package banksupportapi

import "github.com/microbus-io/fabric/define"

var _ = define.None

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "banksupport.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "BankSupport"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 14

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `BankSupport is an LLM agent that answers a signed-in customer's questions about their bank account. Its tools read the balance and the transactions of that customer only.`

// Login shows the login form. When a demo customer signs in, as alice or bob with any password, Login stores a bearer token
// in a cookie and redirects to Demo.
var Login = define.Web{ // MARKER: Login
	Name: "Login",
	Host: Hostname, Method: "ANY", Route: "/login",
}

// Logout removes the cookie that holds the bearer token of the customer, and redirects to Login.
var Logout = define.Web{ // MARKER: Logout
	Name: "Logout",
	Host: Hostname, Method: "ANY", Route: "/logout",
}

// Demo serves the page on which a signed-in customer asks the agent about their account. Posting a question starts the
// Support workflow, and the page then calls DemoStatus until it gets the answer.
var Demo = define.Web{ // MARKER: Demo
	Name: "Demo",
	Host: Hostname, Method: "ANY", Route: "/demo",
	RequiredClaims: "roles->'customer'",
}

// Balance returns the current balance of the signed-in customer's account. It takes the customer from the claims of the
// actor and not from an argument, so that an LLM that calls it as a tool cannot read the account of anyone else.
var Balance = define.Function{ // MARKER: Balance
	Name: "Balance",
	Host: Hostname, Method: "ANY", Route: "/balance",
	RequiredClaims: "roles->'customer'",
	In:             BalanceIn{}, Out: BalanceOut{},
}

// BalanceIn are the input arguments of Balance.
type BalanceIn struct { // MARKER: Balance
}

// BalanceOut are the output arguments of Balance.
type BalanceOut struct { // MARKER: Balance
	BalanceCents int    `json:"balanceCents" jsonschema_description:"BalanceCents is the customer's current balance in cents; negative means overdrawn"`
	Holder       string `json:"holder" jsonschema_description:"Holder is the account holder's name"`
}

/*
Transactions returns the transactions of the signed-in customer's account in a range of dates. Use it to analyze spending
over time. It takes the customer from the claims of the actor and not from an argument, so that an LLM that calls it as a
tool cannot read the account of anyone else.
*/
var Transactions = define.Function{ // MARKER: Transactions
	Name: "Transactions",
	Host: Hostname, Method: "ANY", Route: "/transactions",
	RequiredClaims: "roles->'customer'",
	In:             TransactionsIn{}, Out: TransactionsOut{},
}

// TransactionsIn are the input arguments of Transactions.
type TransactionsIn struct { // MARKER: Transactions
	FromDate string `json:"fromDate,omitzero" jsonschema_description:"FromDate is the inclusive start of the range in YYYY-MM-DD format; empty means no lower bound"`
	ToDate   string `json:"toDate,omitzero" jsonschema_description:"ToDate is the exclusive end of the range in YYYY-MM-DD format; empty means no upper bound"`
}

// TransactionsOut are the output arguments of Transactions.
type TransactionsOut struct { // MARKER: Transactions
	Transactions []TxnView `json:"transactions" jsonschema_description:"Transactions are the customer's ledger entries in the requested range, most recent first"`
}

// Support answers a question of a signed-in customer about their bank account. An LLM looks up the balance and the
// transactions that it needs, and gives its advice, whether to block the customer's card, and a risk score from 0 to 10.
var Support = define.Workflow{ // MARKER: Support
	Name: "Support",
	Host: Hostname, Method: "GET", Route: ":428/support",
	In: SupportIn{}, Out: SupportOut{},
}

// SupportIn are the input arguments of Support.
type SupportIn struct { // MARKER: Support
	Query string `json:"query,omitzero" jsonschema_description:"Query is the customer's natural-language banking question"`
}

// SupportOut are the output arguments of Support.
type SupportOut struct { // MARKER: Support
	Advice    string `json:"advice" jsonschema_description:"Advice is the agent's natural-language answer"`
	BlockCard bool   `json:"blockCard" jsonschema_description:"BlockCard is true when the agent recommends blocking the customer's card"`
	Risk      int    `json:"risk" jsonschema_description:"Risk is a 0-10 assessment of the account's financial risk"`
}

// RunSupport is the only task of the Support workflow. It has an LLM answer the question, with Balance and Transactions as
// its tools, and parses the answer.
var RunSupport = define.Task{ // MARKER: RunSupport
	Name: "RunSupport",
	Host: Hostname, Method: "POST", Route: ":428/run-support",
	In: RunSupportIn{}, Out: RunSupportOut{},
}

// RunSupportIn are the input arguments of RunSupport.
type RunSupportIn struct { // MARKER: RunSupport
	Query string `json:"query,omitzero"`
}

// RunSupportOut are the output arguments of RunSupport.
type RunSupportOut struct { // MARKER: RunSupport
	Advice    string `json:"advice"`
	BlockCard bool   `json:"blockCard"`
	Risk      int    `json:"risk"`
}

/*
DemoStatus returns the answer of a Support workflow that the signed-in customer started with Demo. It waits for the
workflow to stop. If the time budget of the request is about to run out, it returns the status running, and the caller
can call again right away. A flow that another customer started is a 404 error.
*/
var DemoStatus = define.Function{ // MARKER: DemoStatus
	Name: "DemoStatus",
	Host: Hostname, Method: "ANY", Route: "/demo-status",
	RequiredClaims: "roles->'customer'",
	In:             DemoStatusIn{}, Out: DemoStatusOut{},
}

// DemoStatusIn are the input arguments of DemoStatus.
type DemoStatusIn struct { // MARKER: DemoStatus
	FlowKey string `json:"flowKey,omitzero" jsonschema_description:"FlowKey is the key of the flow of the Support workflow"`
}

// DemoStatusOut are the output arguments of DemoStatus.
type DemoStatusOut struct { // MARKER: DemoStatus
	Status    string `json:"status" jsonschema_description:"Status is running, or how the workflow stopped, e.g. completed or failed. The answer is set only if completed"`
	Advice    string `json:"advice"`
	BlockCard bool   `json:"blockCard"`
	Risk      int    `json:"risk"`
	ErrorMsg  string `json:"errorMsg" jsonschema_description:"ErrorMsg is the error of a workflow that failed"`
}
