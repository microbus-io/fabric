---
name: add-websocket-function
description: Adds a function that remote clients of a Microbus application, such as browsers and workers, serve over a WebSocket. Use when the user asks to push to, notify or call browsers, pages, workers or other clients that are connected to the HTTP ingress over a WebSocket, or to update a page live, in real time or without polling.
license: Apache-2.0
metadata:
  author: microbus.io
---

**CRITICAL**: Read `.claude/rules/websockets.txt` before proceeding.

**CRITICAL**: Do NOT explore or analyze other microservices unless explicitly instructed to do so. The instructions in this skill are self-contained to this microservice.

**CRITICAL**: A function that remote clients serve is declared as a `define.OutboundEvent` var on port `:435` in `myserviceapi/definition.go`. Add the declaration and run `cmd/genservice`. It has no handler in `service.go` - the remote clients serve it, and microservices call them by firing the event.

**CRITICAL**: Keep the `// MARKER: MyFunction` comment on the `define.OutboundEvent` var and on its In/Out structs.

## Workflow

Copy this checklist and track your progress:

```
Creating or modifying a function that remote clients serve:
- [ ] Step 1: Read local CLAUDE.md file
- [ ] Step 2: Check that clients can connect
- [ ] Step 3: Determine the signature
- [ ] Step 4: Determine the route
- [ ] Step 5: Determine a description
- [ ] Step 6: Define complex types
- [ ] Step 7: Declare the function in definition.go
- [ ] Step 8: Generate the boilerplate
- [ ] Step 9: Call the clients
- [ ] Step 10: Test the call
- [ ] Step 11: Housekeeping
```

#### Step 1: Read Local `CLAUDE.md` File

Read the local `CLAUDE.md` file in the microservice's directory. It contains microservice-specific instructions that should take precedence over global instructions.

#### Step 2: Check That Clients Can Connect

The microservice is the wrapper of one kind of client. It needs a function that accepts their connections, as Accepting a Client in `.claude/rules/websockets.txt` describes. If it has none, add it first, with the `add-function` skill.

#### Step 3: Determine the Signature

Determine the Go signature of the function, as if the client were a microservice that serves it.

```go
func MyFunction(ctx context.Context, input1 string, input2 ThirdPartyStruct) (output1 map[string]MyStruct, err error)
```

Constraints:
- The first input argument must be `ctx context.Context`
- The function must return an `err error`
- Maps must be keyed by string, e.g. `map[string]any`
- Complex types (structs) are allowed by value or by reference, e.g. `MyStruct` or `*MyStruct`
- All input or output arguments must be serializable into JSON, including complex types
- Arguments must not be named `svc`, `error`, `errors`, `t` or `assert`, nor `ctx` or `err` other than the first input and the last output, nor after a Go keyword or predeclared type, such as `type` or `string`
- Argument names must start with a lowercase letter
- The labels that select the clients are not arguments, unless the client needs them too
- The name must start with an uppercase letter. Name the function after what the client does, e.g. `Message` or `Render`, without the `On` prefix of an event

#### Step 4: Determine the Route

The route is always on port `:435`, and its path is the one that the client serves. Use the name of the function in kebab-case, e.g. `:435/my-function`. Do not use path arguments.

Use the method `POST`.

#### Step 5: Determine a Description

Describe what the client does, starting with the name of the function, in Go doc style: `MyFunction does X in the page`. This becomes the godoc comment on the `define.OutboundEvent` var.

#### Step 6: Define Complex Types

Identify the struct types in the signature and define each in the `myserviceapi` directory following the
`add-type` skill: one file per type, camelCase `json` tags with `omitzero`, and `jsonschema_description` tags.
A type owned by another microservice is aliased rather than redefined. Skip this step if there are no complex types.

Neither `dv8` tags nor a `Validate` method run for these functions, on what is sent or on what a client replies. Check a reply in the code that uses it.

#### Step 7: Declare the Function in `definition.go`

Append the `define.OutboundEvent` var and its In/Out structs to `myserviceapi/definition.go`.

```go
/*
MyFunction does X in the page.
*/
var MyFunction = define.OutboundEvent{ // MARKER: MyFunction
	Name: "MyFunction",
	Host: Hostname, Method: "POST", Route: ":435/my-function",
	In: MyFunctionIn{}, Out: MyFunctionOut{},
}

// MyFunctionIn are the input arguments of MyFunction.
type MyFunctionIn struct { // MARKER: MyFunction
	Input1 string           `json:"input1,omitzero"`
	Input2 ThirdPartyStruct `json:"input2,omitzero"`
}

// MyFunctionOut are the output arguments of MyFunction.
type MyFunctionOut struct { // MARKER: MyFunction
	Output1 map[string]MyStruct `json:"output1"`
}
```

- `Host` is always `Hostname`
- The In struct holds the input arguments excluding `ctx`; the Out struct holds the output arguments excluding `err`
- Leave `omitzero` out of the `json` tags of the Out struct, so that a caller, such as an LLM, sees a 0, a `false` or an empty list. If a result can have no value, make it a pointer, which must have `omitzero`, e.g. `*time.Time` with `json:"closedAt,omitzero"`. `genservice` checks both
- If an In/Out field's type comes from another package (e.g. a `time.Time` field needs `"time"`), add that import to `definition.go`

#### Step 8: Generate the Boilerplate

From the microservice's directory, run the generator. It regenerates `myserviceapi/client.go` (the `MulticastTrigger` and the response wrapper for `MyFunction`) and `manifest.yaml` from the updated `definition.go`. It also scaffolds a placeholder test in `service_test.go`, ready for you to fill in.

```shell
go run github.com/microbus-io/fabric/cmd/genservice .
```

Then verify the microservice compiles with `go vet ./...` from the project root.

#### Step 9: Call the Clients

Fire the event from the endpoint that makes the call, and select the clients by their labels with `httpingressapi.Select`. If there is no such endpoint yet, add one with the `add-function` skill, with the `requiredClaims` of whoever may call the clients.

```go
for r := range myserviceapi.NewMulticastTrigger(svc).
	WithOptions(httpingressapi.Select("my.label", value), pub.Timeout(2*time.Second)).
	MyFunction(ctx, input1, input2) {
	output1, err := r.Get()
	if err != nil {
		svc.LogWarn(ctx, "Calling client", "error", err)
		continue
	}
	// ...
}
```

To send without waiting for the replies, call the trigger without iterating over its response, in a goroutine launched with `svc.Go`. The `ctx` of the endpoint ends when it returns, and the call with it.

```go
svc.Go(ctx, func(ctx context.Context) (err error) {
	myserviceapi.NewMulticastTrigger(svc).
		WithOptions(httpingressapi.Select("my.label", value), pub.Timeout(20*time.Second)).
		MyFunction(ctx, input1, input2)
	return nil
})
```

To call one of many clients, such as a worker, follow Calling One of Many in `.claude/rules/websockets.txt`.

#### Step 10: Test the Call

Skip this step if instructed to be "quick" or to skip tests.

The boilerplate generator created a placeholder test function `TestMyService_MyFunction` in `service_test.go`, tagged with a `// MARKER: MyFunction` comment and a `HINT` block. Add one or more test cases at the bottom of that function, following the pattern shown in its `HINT` comment: have the mock of the HTTP ingress reply as a client, and call the endpoint that fires the event. Do not remove the `HINT` comment.

Always verify the selector, since the mock replies whatever the labels are. Testing in `.claude/rules/websockets.txt` says how to reply as several clients, and how to test a call to one of many.

If the feature or microservice cannot or should not be tested - for example, it starts a daemon or requires a
resource unavailable in the test environment - do not delete the generated test. The generator keys on the test
function's name and would scaffold it again on the next regeneration. Instead, replace the entire body of the
test with a `t.Skip("reason")` explaining why.

#### Step 11: Housekeeping

Follow the `housekeeping` skill.
