---
name: add-web
description: Adds or modifies a web handler of a Microbus microservice, one that works with http.ResponseWriter and http.Request. Use when the user asks to add an HTML page, file download, webhook or raw HTTP endpoint.
license: Apache-2.0
metadata:
  author: microbus.io
---

**CRITICAL**: Do NOT explore or analyze other microservices unless explicitly instructed to do so. The instructions in this skill are self-contained to this microservice.

**CRITICAL**: A web endpoint is declared as a `define.Web` var in `myserviceapi/definition.go` and implemented as a handler in `service.go`. Add the declaration and run `cmd/genservice`.

**CRITICAL**: Keep the `// MARKER: MyWeb` comment on the `define.Web` var.

## Workflow

Copy this checklist and track your progress:

```
Creating or modifying a web endpoint:
- [ ] Step 1: Read local CLAUDE.md file
- [ ] Step 2: Determine the method and route
- [ ] Step 3: Determine a description
- [ ] Step 4: Determine the required claims
- [ ] Step 5: Declare the endpoint in definition.go
- [ ] Step 6: Generate the boilerplate
- [ ] Step 7: Implement the logic in service.go
- [ ] Step 8: Test the handler
- [ ] Step 9: Housekeeping
```

#### Step 1: Read Local `CLAUDE.md` File

Read the local `CLAUDE.md` file in the microservice's directory. It contains microservice-specific instructions that should take precedence over global instructions.

#### Step 2: Determine the Method and Route

The method of the endpoint determines the HTTP method with which it will be addressable. Use `ANY` to accept requests with any method.

The route of the endpoint is resolved relative to the hostname of the microservice to determine how it is addressed. The common approach is to use the name of the endpoint in kebab-case as its route, e.g. `/my-web`.

To set a port other than the default 443, prefix the route with the port, e.g. `:123/my-web`.

Encase path arguments with `{}` , e.g. `/section/{section}/page/{page...}`. If another route of the microservice has the same path but for the names of its arguments, use its names.

Prefix the route with `//` to set a hostname other than that of this microservice, e.g. `//another.host.name:1234/on-something`

#### Step 3: Determine a Description

Describe the endpoint starting with its name, in Go doc style: `MyWeb does X`. This becomes the godoc comment on the `define.Web` var.

Describe **what the endpoint does and the effect it produces**, not who is expected to call it. `"Renders a printable summary of the order"` is good; `"page used by the checkout flow"` is not.

#### Step 4: Determine the Required Claims

For sensitive endpoints outside the trust-root tier, use `requiredClaims` to express who may call them,
for example `roles->'manager' && level>2`. Check the Ports table in `.claude/rules/microbus.md` for reachability.
A route on `:0` can match `:443`, and `:444` can be reachable through ingress in `LOCAL`. Leave an ingress-reachable
endpoint ungated only when its operation is intentionally public. On `:666` trust-root endpoints, leave
`requiredClaims` empty and apply the trust-root ACL and process isolation rules.

#### Step 5: Declare the Endpoint in `definition.go`

Append the `define.Web` var to `myserviceapi/definition.go`. A web endpoint has no In/Out structs.

```go
/*
MyWeb does X.
*/
var MyWeb = define.Web{ // MARKER: MyWeb
	Name: "MyWeb",
	Host: Hostname, Method: "ANY", Route: "/my-web",
}
```

- `Host` is always `Hostname`. `Method` and `Route` come from Step 2
- Add the gating and routing fields only when needed:
  - `RequiredClaims: "roles->'manager' && level>2"` for the claims from Step 4 (omit when public)
  - `TimeBudget: "30s"` to cap the handler's duration (omit for the default)
  - `LoadBalancing: define.None` to multicast to all replicas, or `LoadBalancing: "my-queue"` for a named queue; omit for the default hostname queue

#### Step 6: Generate the Boilerplate

From the microservice's directory, run the generator. It regenerates `myserviceapi/client.go`, `intermediate.go`, `mock.go`, `mock_test.go`, and `manifest.yaml` from the updated `definition.go`. It also scaffolds a placeholder handler in `service.go` and a placeholder test in `service_test.go` for any new feature that lacks one, each ready for you to fill in.

```shell
go run github.com/microbus-io/fabric/cmd/genservice .
```

The generated client method's arity depends on the method, which matters when writing the test in Step 8:
- A body method (`POST`, `PUT`, `PATCH`): `MyWeb(ctx, relativeURL string, body any)`
- A non-body method (`GET`, `HEAD`, `DELETE`, `OPTIONS`, `TRACE`): `MyWeb(ctx, relativeURL string)`
- `ANY`: `MyWeb(ctx, method string, relativeURL string, body any)`

`relativeURL` is resolved against the endpoint's route and may set only the query and the values of the route's path
arguments, e.g. `?id=5`, or `5` for a route `/items/{id}`. A `relativeURL` with a scheme or host, e.g.
`https://other.host/x`, or with a path the route does not match, is refused; use `ForHost` to call another host.

Then verify the microservice compiles with `go vet ./...` from the project root.

#### Step 7: Implement the Logic in `service.go`

The previous step generated a placeholder web handler `func (svc *Service) MyWeb(w http.ResponseWriter, r *http.Request) (err error)` in `service.go`, tagged `// MARKER: MyWeb` and holding a `// TODO` body. Fill in that body; leave the generated signature and godoc as they are. Use `r.PathValue("argName")` to obtain path argument values by name, if needed.

#### Step 8: Test the Handler

Skip this step if instructed to be "quick" or to skip tests.

The boilerplate generator created a placeholder test function `TestMyService_MyWeb` in `service_test.go`, tagged with a `// MARKER: MyWeb` comment and a `HINT` block. Add one or more test cases at the bottom of that function, following the pattern shown in its `HINT` comment. Do not remove the `HINT` comment.

If the feature or microservice cannot or should not be tested - for example, it starts a daemon or requires a
resource unavailable in the test environment - do not delete the generated test. The generator keys on the test
function's name and would scaffold it again on the next regeneration. Instead, replace the entire body of the
test with a `t.Skip("reason")` explaining why.

#### Step 9: Housekeeping

Follow the `housekeeping` skill.
