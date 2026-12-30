---
name: add-outbound-event
description: Adds an outbound event to a Microbus microservice. Use when the user asks to fire, emit or publish an event that other microservices can subscribe to.
license: Apache-2.0
metadata:
  author: microbus.io
---

**CRITICAL**: Do NOT explore or analyze other microservices unless explicitly instructed to do so. The instructions in this skill are self-contained to this microservice.

**CRITICAL**: An outbound event is declared as a `define.OutboundEvent` var in `myserviceapi/definition.go`. Add the declaration and run `cmd/genservice`. An outbound event has no handler in `service.go` - this microservice fires it; other microservices sink it.

**CRITICAL**: Keep the `// MARKER: OnMyEvent` comment on the `define.OutboundEvent` var and on its In/Out structs.

**IMPORTANT**: For an event that browsers or other remote clients are to receive over a WebSocket, on port `:435`, use the `add-websocket-function` skill instead.

**IMPORTANT**: Outbound events are not exposed via OpenAPI. The connector's built-in `:888/openapi.json` handler filters them out automatically.

## Workflow

Copy this checklist and track your progress:

```
Creating or modifying an outbound event:
- [ ] Step 1: Read local CLAUDE.md file
- [ ] Step 2: Determine the signature
- [ ] Step 3: Determine the method and route
- [ ] Step 4: Determine a description
- [ ] Step 5: Define complex types
- [ ] Step 6: Declare the event in definition.go
- [ ] Step 7: Generate the boilerplate
- [ ] Step 8: Trigger the event
- [ ] Step 9: Test the outgoing event
- [ ] Step 10: Housekeeping
```

#### Step 1: Read Local `CLAUDE.md` File

Read the local `CLAUDE.md` file in the microservice's directory. It contains microservice-specific instructions that should take precedence over global instructions.

#### Step 2: Determine the Signature

Determine the Go signature of the outgoing event.

```go
func OnMyEvent(ctx context.Context, input1 string, input2 ThirdPartyStruct) (output1 map[string]MyStruct, err error)
```

Constraints:
- The first input argument must be `ctx context.Context`
- The function must return an `err error`
- Maps must be keyed by string, e.g. `map[string]any`
- Complex types (structs) are allowed by value or by reference, e.g. `MyStruct` or `*MyStruct`
- All input or output arguments must be serializable into JSON, including complex types
- Arguments must not be named `svc`, `error`, `errors`, `t` or `assert`, nor `ctx` or `err` other than the first input and the last output, nor after a Go keyword or predeclared type, such as `type` or `string`
- Argument names must start with a lowercase letter
- If there is an `httpRequestBody`, no other input argument can have the name of one of its fields, e.g. use `personKey` for a `Person` that has a `Key`
- The event name must start with `On` followed by an uppercase letter, and must not be `OnStartup` or `OnShutdown`, the names of the lifecycle callbacks
- Name the event after its subject, e.g. `OnUserUpdated` rather than `OnUpdated`. A sink names its inbound event after the source event, so one microservice cannot sink two same-named events of different sources

#### Step 3: Determine the Method and Route

The method of the endpoint determines the HTTP method with which it will be addressable. The most common approach is to use `POST`.

The route of the endpoint is resolved relative to the hostname of the microservice to determine how it is addressed. The common approach is to use the name of the endpoint in kebab-case as its route, e.g. `/my-event`.

Events should be set on a dedicated port to allow blocking external requests from reaching them. The recommended port to use for events is 417. Prefix the route with the port, e.g. `:417/on-my-event`.

Do not use path arguments in events.

Prefix the route with `//` to set a hostname other than that of this microservice, e.g. `//another.host.name:417/on-something`

#### Step 4: Determine a Description

Describe the event starting with its name, in Go doc style: `OnMyEvent is triggered when X`. This becomes the godoc comment on the `define.OutboundEvent` var.

#### Step 5: Define Complex Types

Identify the struct types in the signature and define each in the `myserviceapi` directory following the
`add-type` skill: one file per type, camelCase `json` tags with `omitzero`, `jsonschema_description` tags,
optional `dv8` validation tags, and an optional pure `Validate` method for cross-field invariants. A type
owned by another microservice is aliased rather than redefined. Skip this step if there are no complex types.

Note that `dv8` tags on an event's In struct are enforced at every sink when the event is received: the
source authors the payload contract and its validation together.

#### Step 6: Declare the Event in `definition.go`

Append the `define.OutboundEvent` var and its In/Out structs to `myserviceapi/definition.go`.

```go
/*
OnMyEvent is triggered when X.
*/
var OnMyEvent = define.OutboundEvent{ // MARKER: OnMyEvent
	Name: "OnMyEvent",
	Host: Hostname, Method: "POST", Route: ":417/on-my-event",
	In: OnMyEventIn{}, Out: OnMyEventOut{},
}

// OnMyEventIn are the input arguments of OnMyEvent.
type OnMyEventIn struct { // MARKER: OnMyEvent
	Input1 string           `json:"input1,omitzero"`
	Input2 ThirdPartyStruct `json:"input2,omitzero"`
}

// OnMyEventOut are the output arguments of OnMyEvent.
type OnMyEventOut struct { // MARKER: OnMyEvent
	Output1 map[string]MyStruct `json:"output1"`
}
```

- `Host` is always `Hostname`. `Method` and `Route` come from Step 3
- The In struct holds the input arguments excluding `ctx`; the Out struct holds the output arguments excluding `err`
- Leave `omitzero` out of the `json` tags of the Out struct, so that a caller, such as an LLM, sees a 0, a `false` or an empty list. If a result can have no value, make it a pointer, which must have `omitzero`, e.g. `*time.Time` with `json:"closedAt,omitzero"`. `genservice` checks both
- If an In/Out field's type comes from another package (e.g. a `time.Time` field needs `"time"`), add that import to `definition.go`

#### Step 7: Generate the Boilerplate

From the microservice's directory, run the generator. It regenerates `myserviceapi/client.go` (the `MulticastTrigger`, the `Hook`, and the response wrapper for `OnMyEvent`) and `manifest.yaml` from the updated `definition.go`. It also scaffolds a placeholder test in `service_test.go` for the event, ready for you to fill in.

```shell
go run github.com/microbus-io/fabric/cmd/genservice .
```

Then verify the microservice compiles with `go vet ./...` from the project root.

#### Step 8: Trigger the Event

The event has no implementation of its own. Trigger it from within other endpoints using the generated trigger.

To fire an event and wait for zero or more responses, loop over the response sequence.

```go
for r := range myserviceapi.NewMulticastTrigger(svc).OnMyEvent(ctx, input1, input2) {
	output1, err := r.Get()
	if err != nil {
		return errors.Trace(err)
	}
	// ...
}
```

To fire and forget, call the trigger without iterating over its response, in a goroutine launched with `svc.Go`. The
`ctx` of the endpoint ends when it returns, and the event with it.

```go
svc.Go(ctx, func(ctx context.Context) (err error) {
	myserviceapi.NewMulticastTrigger(svc).OnMyEvent(ctx, input1, input2)
	return nil
})
```

#### Step 9: Test the Outgoing Event

Skip this step if instructed to be "quick" or to skip tests.

The boilerplate generator created a placeholder test function `TestMyService_OnMyEvent` in `service_test.go`, tagged with a `// MARKER: OnMyEvent` comment and a `HINT` block. Add one or more test cases at the bottom of that function, following the pattern shown in its `HINT` comment. Do not remove the `HINT` comment.

If the feature or microservice cannot or should not be tested - for example, it starts a daemon or requires a
resource unavailable in the test environment - do not delete the generated test. The generator keys on the test
function's name and would scaffold it again on the next regeneration. Instead, replace the entire body of the
test with a `t.Skip("reason")` explaining why.

#### Step 10: Housekeeping

Follow the `housekeeping` skill.
