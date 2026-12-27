# Release Migration

*This release's part of the `upgrade-microbus` skill, read by `SKILL.md` next to it.*

## Release Constants

- **`SOURCE`** = the version this release upgrades **from** (the previous release), e.g. `v1.44.0`.
- **`DEST`** = this release's own version, e.g. `v1.45.0`.

```
SOURCE = v1.52.0
DEST   = v1.53.0
```

## Migration (v1.52.0 -> v1.53.0)

*Phase 1 of `SKILL.md` applies this after it pins `go.mod` to `DEST`, and then regenerates the boilerplate and runs
`go vet` itself.*

The framework's skills move from `.claude/skills/microbus/<skill>` and `.claude/skills/python/<skill>` to
`.claude/skills/<skill>`, where Claude Code discovers them. The handoff installed them there, and left the old folders,
which this migration deletes (1). The project's own files may name the old paths (2). The generated client of the MCP
portal takes the HTTP method (3). An error no longer counts hops (4). A tool of an LLM is named by its method and URL
(5). An external client sees only the properties of an error that are marked for it (6). `flow.Retry` takes a jitter (7). The
foreman's `Continue` and `Fork` take options (8). The weights and the default key of the fairness of
flows change (9). `frame.Of(ctx).Tenant()` is removed (10). The token services refuse large numbers in claims, and their
`JWKS` takes the ID of a key (11). The default `BlockedPaths` of the HTTP ingress block other paths (12). `genservice`
refuses some names of arguments (13). The HTTP egress refuses a response over 4 MB unless its request takes more, and both HTTP
proxies take less memory (14). A time budget that runs out is a `504`, and the fault codes of undelivered requests change
(15). An incoming email of the SMTP ingress has an envelope (16). `gencreds` and `gentopology` read the whole application (17).
The user has to restart the whole application at once, and to scale the weights in the foreman's databases (18).

### 1. Delete the Old Folders of the Skills

Both folders held only the framework's skills. Run from the project root:

```bash
rm -rf .claude/skills/microbus .claude/skills/python
```

### 2. Update References to the Old Paths (Grep-Guided)

Find the files of the project that name the old folders:

```bash
grep -rnIE --exclude-dir=.git --exclude-dir=vendor --exclude-dir=node_modules --exclude-dir=upgrade-microbus \
  '\.claude/skills/(microbus|python)\b' .
```

Remove the `microbus/` or `python/` element from each path to a skill that moved, and rewrite a mention of the folder
itself to `.claude/skills/`. Leave historical records, such as a changelog or a `PROMPTS.md`, as they are.

### 3. Pass the HTTP Method to the Client of the MCP Portal (Grep-Guided)

The MCP portal now answers every HTTP method, so the `MCP` method of its generated clients takes the method as its first
argument after `ctx`. Find the code that calls it, which is rare, since MCP clients connect through the HTTP ingress:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'mcpportalapi\.New(Multicast)?Client' .
```

At each call of `MCP(ctx, relativeURL, body)`, pass the method: `MCP(ctx, "POST", relativeURL, body)`.

### 4. Remove Uses of an Error's Hop (Grep-Guided)

The `errors` module v1.3.0 removes `TracedError.Hop` and `errors.Hop`, which Microbus did not set. Remove any use:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\berrors\.Hop\(|\.Hop\b' .
```

A match on a type of the project's own is unrelated: leave it.

### 5. Name the Tools of an LLM by Method and URL (Grep-Guided)

The `toolURLs` of `Chat` and `ChatLoop` take the method of each endpoint with its URL, such as
`GET https://my.service/path`. A URL without one stands for `POST`, and fails with a `400` if the endpoint takes another
method, where it handed the LLM every endpoint at that URL. Find the lists of tools:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'llmapi\.New[A-Za-z]+\(|\btoolURLs\b|\bToolURLs\b' .
```

In each list that reaches `Chat` or `ChatLoop`, replace `.URL()` of an endpoint with `.MethodURL()`, e.g.
`calculatorapi.Arithmetic.MethodURL()`. Leave the other uses of `URL()`, such as in a workflow graph, `flow.Subgraph` or
the foreman's `Create`. Change the tests that compare the list in the same way. If tools come from a config or a
database, tell the user to add their methods.

A web handler is refused as a tool with a `400`, since nothing describes its input to the LLM. Replace one with a function
that does its work.

### 6. Mark the Error Properties That Clients Read (Grep-Guided)

The HTTP ingress no longer shows external clients the properties of an error, such as `"field"` in
`errors.New("invalid", http.StatusBadRequest, "field", name)`, in the `LAB` and `PROD` deployments. It shows those whose name
ends with a bang, `"field!"`, without the bang. It used to show all but those that start with an underscore. `LOCAL` and
`TESTING` still show all, so no test fails. Find the properties that the project sets:

```bash
grep -rnE -A8 --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'errors\.(New|Trace)\(|\.Properties' . \
  | grep -E 'errors\.(New|Trace)\(.*, *"[A-Za-z_][A-Za-z0-9_.-]*", *[^ ]|-[0-9]+-[[:space:]]*"[A-Za-z_][A-Za-z0-9_.-]*", *[^ ]|\.Properties'
```

The search does not find every form. Look also for a name that is held in a constant or a variable, such as
`errors.New("invalid", fieldKey, name)`, for properties that are collected in a list first, as in
`props = append(props, "field", name)` and then `errors.New("invalid", props...)`, and for functions of the project that make
its errors.

Then look for code of the project's frontends that reads properties from the `err` object of an error response, such as
`body.err.field`. Show the user the list, and ask which of them a web page, a mobile app or an outside client reads, since
only they know of those outside the project. Add the bang to the name of each. If Go code reads the property too, as in
`errors.Convert(err).Properties["field"]`, set it under both names instead. Show the user any that should not go out, such as
a SQL statement, rather than mark it. An underscore at the start of a name has no meaning any more, and can stay.

### 7. Pass a Jitter to `flow.Retry` (Grep-Guided)

`flow.Retry` takes a jitter, a number from 0 to 1, before its last argument. It is the share of each delay that is random, so
that steps that fail together do not all come back together. Find the calls:

```bash
grep -rnE -A4 --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\.Retry\(' .
```

- `flow.Retry(time.Second, 2.0, time.Minute, time.Hour)` becomes `flow.Retry(time.Second, 2.0, time.Minute, 0.2, time.Hour)`.
- Pass `0` where the first delay is zero, or where the task polls at a fixed interval.
- Where the code scales the delays by a random factor of its own, remove the factor, and pass the jitter instead.
- Where the first delay is a wait that a dependency asked for, such as a `Retry-After`, the jitter would cut it short. Call
  `flow.Sleep` with that wait, which is added to the delay, and give `Retry` a backoff of its own, such as
  `flow.Retry(time.Second, 2.0, time.Hour, 0.2, 24*time.Hour)`.

### 8. Pass Options to the Foreman's `Continue` and `Fork` (Grep-Guided)

Both take a `*workflow.FlowOptions` as their last argument. Find the calls, and the tests that mock them:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\.(Continue|Fork)\(|Mock(Continue|Fork)\(' .
```

- At a call, pass `nil`, which keeps the options of the source flow: `Continue(ctx, flowKey, additionalState, nil)`.
- In a test that mocks either, add `opts *workflow.FlowOptions` as the last argument of the handler that is given to
  `MockContinue` or `MockFork`.

### 9. Set the Fairness of Flows (Grep-Guided)

The default `FairnessWeight` is now `1000`, where it was `1`, so that a key can get less than the default share too. Find the
weights of the project, and multiply each by 1000, up to the maximum of 1,000,000:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'Fairness(Weight|Key)' .
```

A flow that sets no `FairnessKey` no longer gets one from the `tid` or `tenant` claim of its actor. If the project has
tenants, set `FairnessKey` in the options of each `Create` and `Run` that starts a flow for one, from that claim. Otherwise a
tenant that starts many flows holds up all others, which nothing reports.

The weights that are stored in the foreman's databases have to be multiplied too, which the user does (18).

### 10. Replace `frame.Of(ctx).Tenant()` (Grep-Guided)

`Tenant` is removed. It returned the `tid` or `tenant` claim as a number, and `0`, with no error, if the claim was missing or not
a number, such as a UUID. Find the calls:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\.Tenant\(\)' .
```

Parse the claim into a struct of the project instead, with the name and the type that its tokens have, and require it on the
endpoints that need a tenant, as Multi-Tenancy in `.claude/rules/sequel.txt` shows. If the tenants of the project are not numbers, tell the user:
all of them were tenant `0` to this code, so their data may be mixed, and a tenant column that is a number cannot hold their
IDs, so it needs a migration of its own.

### 11. Update the Uses of the Token Services (Grep-Guided)

`Mint` of `bearer.token.core` and `access.token.core` refuses claims that hold a number of 2^53 or more, about 9 * 10^15, which
was rounded when the token was read, possibly to the ID of someone else. Find the claims that the project mints, and those
that its claims transformers set:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\.Mint\(|AddClaimsTransformer' .
```

If an ID among them can be that large, such as a Snowflake ID, make it a string wherever the claim is written and read: at the
mint, in the transformers, in the structs that the claims are parsed into, where an `int64` field takes the tag
`json:"uid,string"`, and in `requiredClaims` and `IfActor`, which need quotes around it. Tell the user that those whose token
holds such a number have to sign in again, and that a workflow that runs for one of them during the upgrade fails.

The `DefaultTokenLifetime` config of `access.token.core` is removed. It had no effect, since every request has a time budget,
which is the lifetime of the token. Remove it from the config files and the code:

```bash
grep -rnI --exclude-dir=.git --exclude-dir=vendor --exclude-dir=node_modules --exclude-dir=.claude 'DefaultTokenLifetime' .
```

Look in `config.local.yaml` by its path too, here and in step 14, since a search may skip the files that git ignores.

`JWKS` of both token services takes the ID of the key that the caller needs, and `LocalKeys` of `access.token.core` a hash of
the keys that the caller holds. Find the code that calls or mocks them, which is rare, since only the framework needs them:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '(JWKS|LocalKeys)\(' .
```

- At a call, pass the ID of the key, or `""` for none: `JWKS(ctx, "")` and `LocalKeys(ctx, "")`.
- In a test, add `kid string` to the arguments of the handler that is given to `MockJWKS`, and `knownHash string` to that of the
  access token service's `MockLocalKeys`.
- If the project replaces a token service with one of its own at the same hostname, its `JWKS` should take the `kid` argument,
  and return that key also if another replica signs with it. A verifier asks one replica, and takes a key that is missing from
  the response for an unknown one. It no longer drops a key that a response omits, but lets it expire at its max age.

### 12. Check the Routes Against `BlockedPaths` (Grep-Guided)

The default `BlockedPaths` of `http.ingress.core` now block everything under the paths of some products that are often
probed, such as `/solr/*` and `/actuator/*`, where they blocked single files, and any path that ends in `.env`. Skip this step if
the project sets `BlockedPaths` itself. Otherwise find the hostnames and routes that are now blocked:

```bash
grep -rnE --include='definition.go' --exclude-dir=vendor --exclude-dir=.claude \
  -e '(Hostname *= *["`]|Route: *["`](https:)?//)(_ignition|actuator|api/sonicos|autodiscover|catalog-portal|cf_scripts|ecp|geoserver|mifs|owa|solr)(:443|:0)?["`/]' \
  -e '(Hostname *= *|Route: *)["`][^"`]*\.env(:443|:0)?/?["`]' .
```

Of a microservice whose hostname ends in `.env`, only the root path is blocked. If there are any, set `BlockedPaths` of
`http.ingress.core` in `config.yaml` to the default without the entry that blocks them. The value replaces the default, so it needs
the other entries too. The default is in `coreservices/httpingress/manifest.yaml`, in the directory that
`go list -m -f '{{.Dir}}' github.com/microbus-io/fabric` prints.

### 13. Rename the Arguments That `genservice` Refuses

`genservice` now refuses an argument of a function or an event that has the name of a field of its `httpRequestBody`, such as the
`key` of `PUT /persons/{key}` where the `Person` in the body has a `Key`. It also refuses two routes that differ only in the names of
their path arguments, such as `GET /persons/{key}` and `PUT /persons/{personKey}`. Find them:

```bash
find . -path '*api/definition.go' -not -path './vendor/*' -not -path './.claude/*' | while read -r def; do
  svcdir="$(dirname "$(dirname "$def")")"
  go run github.com/microbus-io/fabric/cmd/genservice -check "$svcdir" 2>&1 |
    grep -E 'has the name of a field|differ only in the names' | sed "s|^|$svcdir: |"
done
```

Rename the argument in the `definition.go` as the error says, together with the parameter of its handler in `service.go`, and run
it again, since it reports one error of a microservice at a time. The generated client takes arguments by their position, so its
callers do not change. Those that name the argument do, such as with `pub.QueryArg`. The name of a path argument is not in the
URL that clients use. That of a query argument is, so ask the user before renaming one that clients outside the project may use.

A renamed path argument also changes the function as a tool of an LLM. Search the code for the old name in braces, such as
`{key}`, to find the tools that are given to `Chat` or `ChatLoop` as a literal URL, and use the `MethodURL()` of the endpoint
instead. The name that an LLM and an MCP client know the tool by changes too, so an MCP client must list the tools again. If the
project stores the names of tools, such as in a list of those that a client may call, tell the user to correct them.

### 14. Raise the Limit of Large Responses (Grep-Guided)

The HTTP egress now refuses a response whose body is larger than 4 MB, decompressed, with a `502`, unless its request sets the header
`Max-Response-Size` to a higher limit, in bytes. No test that mocks the egress fails for it. Find the requests:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'httpegressapi\.New(Multicast)?Client' .
```

Work out for each whether its response can be that large, such as a file, an image, an export, a report or a list without a limit. Ask
the user where the code does not tell. Set the header on those that can, with a limit that fits what they expect:

- On a request that is given to `Do`: `req.Header.Set("Max-Response-Size", strconv.Itoa(500<<20)) // 500MB`.
- With `Get` and `Post`: `httpegressapi.NewClient(svc).WithOptions(pub.Header("Max-Response-Size", strconv.Itoa(500<<20)))`.

A helper that all the requests to one API share, such as the `makeWebRequest` of an imported OpenAPI document, can take the limit of the
largest. Rather than raise `MaxResponseSize` in `config.yaml`, which is the limit of all requests that do not set one, set the header.

`RequestMemoryLimit` of `http.ingress.core` and `ResponseMemoryLimit` of `http.egress.core` now default to a quarter of the memory of the
process, where they were 4096 MB, and the bodies held at once may take a quarter of either, where they could take half. Find those that
the project sets:

```bash
grep -rnIE --exclude-dir=.git --exclude-dir=vendor --exclude-dir=node_modules --exclude-dir=.claude \
  '(Request|Response)MemoryLimit' .
```

Double a value that was chosen for the size of the bodies that it takes, if the process has the memory, and offer to remove one of 4096,
which was the default. Change the tests that depend on the half. If the project relays large uploads or downloads, tell the user how much
a process now takes at once by default: a sixteenth of its memory, such as 128 MB of 2 GB, for each of the two.

The egress also ignores a TLS dialer of `http.DefaultTransport`, and logs a warning. Search the project for `DialTLS`, and if it sets one
there, such as to pin certificates, tell the user that it does not apply to requests through the egress.

### 15. Update the Checks for Timeouts and Undelivered Requests (Grep-Guided)

A time budget that runs out, on a call to a microservice or in a task, is now a `504` without a fault code, where it was a `408`
marked `time_budget`. A request that no microservice takes is marked `undelivered`, where it was marked `ack_timeout`. Code that
checks for the old values compiles, and no longer matches, so that a task may no longer retry after a timeout, or a missing
microservice may be taken for a missing record. Find it:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude \
  'ack_timeout|time_budget|StatusRequestTimeout|\b408\b|AckTimeouts|GatewayErrors|\*httpx\.ResponseRecorder\)' .
```

- Replace the fault code `ack_timeout` with `undelivered`. It is also the code of a `503` now, with which a microservice that is
  shutting down refuses a request, so a check for the code alone matches both.
- Replace a check for the fault code `time_budget` with one for the status `http.StatusGatewayTimeout`.
- Replace `http.StatusRequestTimeout` with `http.StatusGatewayTimeout` where it is about the error of a call to a microservice, or
  the `onErr` of a task, such as in the condition of a `flow.Retry`. Keep it for the foreman's `Run` and `Await`, which still end
  a wait that ran out with a `408`, for a subgraph whose graph did not load in time, for a `408` that the project returns itself,
  and for one of a remote server that is called through the HTTP egress. Check for both if the code does not tell.
- Replace `foremanapi.AckTimeouts` with `foremanapi.UndeliveredTasks`.
- Remove `httpingress.GatewayErrors` and `middleware.GatewayErrors()`, which have nothing left to do. If a middleware of the
  project is inserted before or after it, insert that one after `httpingress.Logger`.
- The `http.ResponseWriter` of a web handler is now an `*httpx.MultiResponseRecorder`, so `w.(*httpx.ResponseRecorder)` no longer
  matches there. Use the methods of `http.ResponseWriter` if they do, or else assert the new type, which embeds the other one. A
  middleware of the HTTP ingress still gets an `*httpx.ResponseRecorder`.

Update the project's tests that expect a `408`, or one of the codes, too. Then look for dashboards, alerts and scripts of the
project that name the foreman's metric `microbus_foreman_timeout_requests`, which is now `microbus_foreman_undelivered_tasks`:

```bash
grep -rnIE --exclude-dir=.git --exclude-dir=vendor --exclude-dir=node_modules --exclude-dir=.claude \
  'foreman_timeout_requests' .
```

The HTTP ingress now receives the requests to port `:435` of every microservice, and serves `/sockets/client.js`. Move an
endpoint of the project that is on that port, or at that path, elsewhere:

```bash
grep -rnE --include='definition.go' --exclude-dir=vendor --exclude-dir=.claude '":435|:435/|"//sockets/client\.js' .
```

### 16. Update the Handlers of Incoming Emails (Grep-Guided)

`smtpingressapi.Email` was another name of `letters.Email`, and is now a struct that embeds it, along with an `Envelope` of what the
sending server said about the message. The SMTP ingress no longer adds the headers `Delivered-To` and `Received`, so one of that name
is now one that the author of the message wrote. Code that reads it compiles, and trusts the author. Find the handlers:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'smtpingressapi\.|letters\.Email|Delivered-To' .
```

- Have a handler that takes a `*letters.Email` take a `*smtpingressapi.Email`. The fields of the embedded one are read as before.
- Read the recipients from `email.Envelope.Recipients`, in place of the header `Delivered-To`, which named the first one only, and
  the IP of the client from `email.Envelope.ClientIP`, in place of `Received`.
- In a test, write `smtpingressapi.Email{Email: letters.Email{Text: "..."}}` for `smtpingressapi.Email{Text: "..."}`.

### 17. Check the NATS Permissions

`gencreds` and `gentopology` no longer take `--manifests`. Replace it with `--bundle` and the `main.go` of the application, in the
scripts of the project's deployment too:

```bash
grep -rnIE --exclude-dir=.git --exclude-dir=vendor --exclude-dir=node_modules --exclude-dir=.claude -e '-manifests\b' .
```

`gencreds` now also sees the calls that a microservice makes from code outside its directory, such as those of a claims
transformer in `main.go`, which had no permission in production. It warns of a call whose microservice the code does not show,
such as one kept in a variable or a map, and of a request whose URL is known only at run time, which was silently permitted
everything. The new options `pub.Grant` and `pub.GrantURL` declare the endpoints of such a request. It reads code that compiles, so
run it after `SKILL.md` regenerated the boilerplate and `go vet` passed. Run it for each application of the project, and resolve its
warnings as `.claude/rules/acl.txt` describes:

```bash
go run github.com/microbus-io/fabric/cmd/gencreds --bundle main/main.go --check
```

### 18. Tell the User

**Tell the user first that this version cannot run beside the previous one.** The microservices do not agree on the fault codes and
the statuses above, so that work can run twice while old and new replicas talk to each other. Shut down the whole application, and
start it with the new version, rather than replace the replicas one after another.

If the project runs workflows, and keeps the databases of its foreman, give the user these statements to run on each shard while
everything is shut down, one time only. Otherwise the flows that are open get a thousandth of the share of new ones:

```sql
UPDATE dwarf_flows SET fairness_weight = CASE WHEN fairness_weight >= 1000 THEN 1000000 ELSE fairness_weight * 1000 END;
UPDATE dwarf_steps SET fairness_weight = CASE WHEN fairness_weight >= 1000 THEN 1000000 ELSE fairness_weight * 1000 END;
```

A flow that continues or forks an archived one takes over its weight. If the project does that, the first statement is for the
`dwarf_flows_<day>` tables of the archive too.

If the project has alerts that look for the text of an error of the HTTP servers or of the NATS connection in the message of a log, tell
the user that the message is now always `HTTP server` or `NATS connection`, and that the text is in the attribute `error`.

Microservices can now call browsers and other clients that keep a WebSocket open to the HTTP ingress, such as to push a message to a
page. The rules are in `.claude/rules/websockets.txt`, and the skill is `add-websocket-function`. WebSockets are on by default, and
no client can open one until a microservice calls `AllocateSocket`. If a proxy is in front of the ingress, it has to pass on
WebSocket upgrades. To rule them out, set `WebSocketsEnabled` of `http.ingress.core` to `false`.

Claude Code now loads the skills on its own: each can be run as a slash command, such as `/add-function`, and Claude may
follow one when a request matches its description. A session that started before the upgrade may need a restart to list
them. The framework's skills carry `author: microbus.io` in the `metadata` of their `SKILL.md`, and every later upgrade
deletes and replaces the skills that do, so a skill the project copies from one of them must drop that line.

The review skills now write what they find to files beside the code, where they only reported it, and the new
`fix-microservice` skill works through them. Public findings go in `TODO.md`, which is committed, and private ones, such as
those about security, in `TODO.local.md`, which git ignores if `.gitignore` has `*.local.*`. If the project's source code is
public, the user may prefer to keep all findings local, by saying so in the `CLAUDE.md` at the root.

`Chat` and `ChatLoop` now tell the LLM when it calls a tool that does not exist, and `ChatLoop` when a workflow tool
fails, where the conversation failed. Both fail with a `502` if the LLM's final turn, after the limit of tool rounds,
stops to use a tool (`tool_use`), where they returned the conversation as if it were done. A tool call in a turn that
stops for another reason, such as a refusal, is not run, and gets a result that says so. `ChatLoop` used to run it. If the
project has an LLM provider of its own, a microservice that implements `Turn`, check that it returns
`llmapi.StopReasonToolUse` with every turn that calls tools. Check too that it sends the new `Attachments` of a
`ToolResult`, which a tool that returns an image has, or tells the model of them: they are not in the `Output`.

The providers of Claude, ChatGPT and LiteLLM now send the attachments of a message to the model, where they ignored them. If
the project sets `Attachments`, tell the user that the model now sees them, at the cost of their tokens, and that a turn
fails with a `400` if the provider or the model does not take one, such as audio with Claude.

A result of a function that is a tool, and has a string `mediaType` and a `[]byte` `data` in its JSON, is now an attachment:
`Chat`, `ChatLoop` and the MCP portal take it out of the JSON, and show it to the model as an image or a file. That includes
types of the project that happen to have these fields, not only `llmapi.Attachment`. Look for them, and tell the user of any.

An LLM and an MCP client now see all the arguments of a function with an `httpRequestBody`, where they saw only the fields of the
body, and the others were always zero.

A workflow that `ChatLoop` runs as a tool now gets only the arguments that its `In` struct declares, and the LLM gets only
the fields that its `Out` struct declares, where both were the whole state. For each workflow of the project in a list of
tools, check that its tasks do not read from the initial state a field that `In` lacks, and that `Out` has all that the
LLM needs. Ask before adding a field to `Out`, since it goes to the provider of the LLM. Tell the user that a conversation
that is running during the upgrade keeps its tools as they were resolved before it, until it ends: their old input
schemas, and no output schemas, so the LLM still gets the whole final state of its workflow tools.

A conversation of `ChatLoop` that was saved before the upgrade holds its tools without their methods. When it is
continued, each stands for the `POST` endpoint at its URL: the conversation fails if there is none, and is offered that
one alone if the URL has others too. To continue such a conversation with the right tools, pass them in the state given to
the foreman's `Continue`, beside the `items`, as `"toolURLs"` with the `MethodURL()` of each, which replaces the saved
list.

If the project adds a claims transformer to the access token service, an error of it with status `401` or `403` no longer fails
a request or a step of a workflow. Both go on without an actor. A step whose transformer fails with a `5xx` is sent again
later, where the flow failed. The rules in `.claude/rules/auth.txt` tell how a transformer should respond to a user who was
deleted, that it should delete the claims that no longer apply, and that it should not return the `401` or `403` of something
that it calls, which would make every user anonymous: offer to check the project's transformers for all three. They also tell
how to keep a transformer from undoing the claims that a microservice adjusted to impersonate its actor: if the project mints
such claims, offer to check that too.

The key that signs bearer tokens is now rotated in two steps, where it took three, and the new `CompromisedPrivateKey` config of
`bearer.token.core` revokes a key that leaked. The production deployment guide on the documentation site describes both.

If the project runs Python with `pyvenv`, which is now v1.2.0, tell the user what changed in the behavior of their Python
code. A result with a `NaN` or an `Infinity` fails the call with a `ValueError`, where the caller waited for a reply that
never came: return `None` in its place. Integers beyond 2^53 are no longer rounded. A `print` no longer corrupts the results,
and reading stdin gets an end of file.

The MCP portal now supports revision `2026-07-28` of MCP beside `2025-11-25` and `2025-06-18`, with nothing to configure. It
no longer supports the revisions before those, nor a request that does not name its revision in the `MCP-Protocol-Version`
header, other than `initialize`. A client whose bearer token is invalid or expired gets a `401`, where it got the open tools.
The portal lists only functions as tools, where it listed web handlers too. Ask whether MCP clients use a web handler of the project as a tool:
if one is to stay a tool, add a function that does its work.
