# Release Migration

*This release's part of the `upgrade-microbus` skill, read by `SKILL.md` next to it.*

## Release Constants

- **`SOURCE`** = the version this release upgrades **from** (the previous release), e.g. `v1.44.0`.
- **`DEST`** = this release's own version, e.g. `v1.45.0`.

```
SOURCE = v1.54.0
DEST   = v1.55.0
```

## Migration (v1.54.0 -> v1.55.0)

*Phase 1 of `SKILL.md` applies this after it pins `go.mod` to `DEST`, and then regenerates the boilerplate and runs
`go vet` itself.*

A few functions and configs are removed (1). Two missing values no longer compare as equal in a boolean expression (2).
Port `:127` is private to the replicas of a microservice (3), the HTTP ingress keeps the user's bearer token to itself
(4), and a few endpoints and settings of the core microservices change (5). Then tell the user what else changed, and how
to deploy (6).

### 1. Replace What Is Removed (Grep-Guided)

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude \
  '\.IfActor\(|HistoryMermaid|llmapi\.PendingToolCalls\(|errors\.Severity\(|\.Severity\b|AllowedOriginsStr|PortMappingsStr|SetAllowedOrigins\(|SetPortMappings\(' .
```

- **`frame.Of(ctx).IfActor(expr)`:** parse the claims that the expression names into a struct, and check them in Go. The
  names in the `json` tags must match those of the claims exactly.

  ```go
  // Before
  ok, err := frame.Of(ctx).IfActor("roles->'admin'")

  // After
  var actor struct {
  	Roles []string `json:"roles"`
  }
  _, err := frame.Of(ctx).ParseActor(&actor)
  if err != nil {
  	return errors.Trace(err)
  }
  ok := slices.Contains(actor.Roles, "admin")
  ```

  An expression in `RequiredClaims` stays as it is.
- **`HistoryMermaid` of `foremanapi`,** which the `creditflow` and `flightbooking` examples called, also in copies that
  the tour made: get the steps from `History` and render them. The result is the text that `format=raw` returned. Remove
  a mock of `HistoryMermaid`, and mock `History` instead.

  ```go
  steps, err := foremanapi.NewClient(svc).History(ctx, flowKey)
  if err != nil {
  	return errors.Trace(err)
  }
  diagram := workflow.NewFlowRenderer(steps).WithLinks("step").Render()
  ```
- **`llmapi.PendingToolCalls(items)`:** loop over the items, and take the `ToolCall` of each one that has it.
- **`errors.Severity` and the `Severity` of a `TracedError`:** remove their use. The status code of an error decides how it
  is logged.
- **`SetAllowedOrigins` and `SetPortMappings` of the HTTP ingress,** and their types: use the configs of step 5.

### 2. Check the Expressions That Compare Two Claims or Fields (Grep-Guided)

The `boolexp` module v1.6.1 evaluates the expressions of `RequiredClaims` and the `when` of a transition of a workflow.
`a==b`, `a<=b` and `a>=b` are false when both `a` and `b` are missing, where they were true. A negation such as `!(a==b)`
is true then, where it was false, and can let in an actor that it was meant to refuse. Find the expressions:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude \
  'RequiredClaims|AddTransition(When|Switch)\(|boolexp\.(Eval|Parse|Validate)\(' .
```

Only an expression that compares a claim or a field with another one is affected. One that compares with a constant, such
as `tier=='gold'`, keeps its result. In each that is affected, start with the negated ones, and decide what a missing
value should mean:

- To refuse if either is missing, add a check: `dept!=nil && owner!=nil && !(dept==owner)`.
- To accept if both are missing, say so: `dept==owner || (dept==nil && owner==nil)`.

Ask the user if the code does not tell which one is meant.

### 3. Move Endpoints Off Port `:127` (Grep-Guided)

Only the replicas of a microservice can call its endpoints on port `:127` now. A call from any other microservice, an
event included, fails with a `500`.

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude ':127\b' .
```

Leave out the matches that are not routes, such as an address. Move an endpoint that another microservice calls, or an
event that another one sinks, to a port such as `:444`, or `:417` for an event. An endpoint that only the replicas call
stays, and does not have to check `FromHost` any longer.

A test that calls such an endpoint calls it with the client of the microservice under test rather than of the tester.

### 4. Find the Code That Relies on the User's Bearer Token (Grep-Guided)

The HTTP ingress removes the tokens of `bearer.token.core` from the `Authorization` header and the `Authorization` cookie of
a request before it passes the request on. All other credentials go through as before.

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '"Authorization"|middleware\.Authorization\(' .
```

- **A handler that reads the user's token from the request,** such as to call another microservice through the ingress on
  the user's behalf, calls it over the bus instead, with the `ctx` of the request, which carries the actor.
- **`middleware.Authorization` with a callback of the project's own** calls it only for tokens of `bearer.token.core`. If the
  callback accepts tokens of another issuer, or keys that are not a JWT, nothing calls it for them any more, and their
  requests go on without an actor. Write a middleware of the project's own for them: it reads the credential, verifies it,
  mints an access token with `accesstokenapi.NewClient(svc).Mint`, and sets it with `frame.Of(r).SetToken`. Agree on this with
  the user, since `Mint` is a trust root.

Look also at the pages and clients that send a bearer token in the header:

```bash
grep -rnE --include='*.js' --include='*.ts' --include='*.html' --exclude-dir=vendor --exclude-dir=node_modules --exclude-dir=.claude \
  'Authorization.*Bearer' .
```

A token in the header that is refused, such as for having expired, fails the request with a `401`, on a public endpoint
too, where the request went on without an actor. Have the client discard the token when it gets a `401`, and leave it
out of the request to log in.

### 5. Update the Use of the Core Microservices (Grep-Guided)

- **Configs of the HTTP ingress.** `PortMappings` and `AllowedOrigins` are removed. They had to be empty, so remove them from the
  config files. `AllowedInternalPorts`, `AllowedCredentialedOrigins` and `AllowedUncredentialedOrigins` take their place.

  ```bash
  grep -rnE --include='*.yaml' --include='*.yml' --exclude-dir=vendor --exclude-dir=.claude \
    'PortMappings:|AllowedOrigins:|secret_?[kK]ey|gpt-((pro|mini|nano)-)?latest' .
  ```

- **The secret key of `metrics.core`** is accepted only in the `Authorization: Bearer` header. Change a scraper, or a script, that
  sends it in the `secretKey`, `secretkey` or `secret_key` query argument. A wrong key is a `401`, where it was a `404`.
- **Endpoints of `foreman.core`.** `Await` is at `:444/await`, where it was at `:444/wait-for-stop`, and `Create` accepts only
  `POST`. The generated client uses both. Look for calls by URL:

  ```bash
  grep -rnE --exclude-dir=vendor --exclude-dir=.claude --exclude-dir=.git 'wait-for-stop|foreman\.core(:444)?/create' .
  ```

- **Models of ChatGPT.** The aliases `gpt-latest`, `gpt-pro-latest`, `gpt-mini-latest` and `gpt-nano-latest` are gone. Use a tier,
  `smart`, `default` or `fast`, or one of `gpt-astra-latest`, `gpt-sol-latest`, `gpt-terra-latest` and `gpt-luna-latest`:

  ```bash
  grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'gpt-((pro|mini|nano)-)?latest' .
  ```

- **`Effort` with `lite.llm.core`** is always sent. A model that does not take it fails the request with a `400`. Leave it out for
  such a model, or set `drop_params` in LiteLLM.
- **Tests of events.** The hint that `genservice` wrote in the test of an event checked only the responses that arrived, so a test
  written after it passes if none does. In each loop over a trigger, count the responses, and check the count after it with
  `assert.Equal(1, responses)`, or the number that the test expects:

  ```bash
  grep -rnE --include='*_test.go' --exclude-dir=vendor --exclude-dir=.claude 'range .*[tT]rigger' .
  ```

### 6. Tell the User

**Tell the user to deploy this version in a maintenance window:** rebuild every microservice of the application, regenerate
the NATS credentials with `gencreds`, stop every replica of the old version, the task servers included, and start the new
ones with the new credentials. The two versions do not work together on one bus: their replicas do not get each other's
cache and sync messages, and their clients call endpoints that have moved.

If the project writes its NATS permissions by hand, each microservice needs two more, where `<self>` is its hostname with
underscores for the dots:

```
PUB <plane>.private.127.<self>.<self>.>
SUB <plane>.private.127.*.<self>.>
```

Tell the user also, as far as it applies to the project:

- A `4xx` is logged as info, where all but a `404` were warnings. An alert on those warnings should watch the status code of
  `microbus_server_request_duration_seconds` instead.
- A request that ends with a `503` no longer has its trace exported in `PROD`. It is still logged as an error.
- The two Grafana dashboards of Microbus leave out port `127`, as they do `888`. Take them again from the `setup/grafana` directory of
  the framework, and change `port!="888"` to `port!~"127|888"` in panels of the project's own.
- The tiers of ChatGPT are other models, which can change what the user pays.
- `ChatLoop` waits for a provider that is off the bus for up to `RateLimitHorizon`, 96 hours by default. A mistyped provider keeps a
  flow waiting too. It also runs again a tool that a shutdown of `llm.core` cut off, so a tool that must not run twice should be a workflow.
- The examples of Microbus, other than `helloworld`, refuse to start in `LAB` and `PROD`. Look in `main` for imports of
  `github.com/microbus-io/fabric/exampleservices`.
