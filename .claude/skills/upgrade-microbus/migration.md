# Release Migration

*This release's part of the `upgrade-microbus` skill, read by `SKILL.md` next to it.*

## Release Constants

- **`SOURCE`** = the version this release upgrades **from** (the previous release), e.g. `v1.44.0`.
- **`DEST`** = this release's own version, e.g. `v1.45.0`.

```
SOURCE = v1.55.0
DEST   = v1.56.0
```

## Migration (v1.55.0 -> v1.56.0)

*Phase 1 of `SKILL.md` applies this after it pins `go.mod` to `DEST`, and then regenerates the boilerplate and runs
`go vet` itself.*

The fields of Out structs are in the reply also when they are zero, other than a nil pointer (1), which code that reads replies as JSON can
notice (2). The `Temperature` of an LLM call is a pointer (3). The `dv8` module is stricter about its tags, and treats
pointers differently (4). An interrupt of a workflow has a name, by which it is answered (5). Then tell the user what else
changed, and how to upgrade the databases of the foreman (7). In between, look for two declarations that are now refused (6).

### 1. Take `omitzero` Off the Out Structs (Scripted)

`genservice` refuses `omitzero` and `omitempty` in the `json` tag of a field of an Out struct, unless the field is a pointer,
which must have `omitzero`. Run this from the root of the project. It corrects the tags of the Out struct of every
function, event, task and workflow, and of no other struct:

```bash
find . \( -path ./vendor -o -path ./.claude \) -prune -o -name definition.go -path '*api/definition.go' -print \
  | while read -r def; do
      dir=$(dirname "$def")
      outs=$(cat "$dir"/*.go | perl -0777 -ne 'print join "|", /\bOut:\s*(\w+)\{\}/g')
      if [ -n "$outs" ]; then
        OUTS="$outs" perl -i -pe \
          'if (/^type ($ENV{OUTS}) struct \{/ .. /^\}/) {
             if (/^\s*\w+(,\s*\w+)*\s+\*/) { s/(json:"[^"]*?),omitempty\b/$1,omitzero/ }
             else { s/(json:"[^"]*?),omit(zero|empty)\b/$1/ }
           }' "$dir"/*.go
        gofmt -w "$dir"
      fi
    done
```

If `genservice` still names a field, such as one of a struct that is declared in a `type ( ... )` group, correct its tag by
hand, as the error says.

### 2. Check the Code That Reads Replies as JSON (Grep-Guided)

A generated client reads the replies as before. Code that reads the JSON itself now finds every field of the Out struct that is not a nil pointer: a
0, a `false`, an empty string, `[]` for a nil slice, `{}` for a nil map, `null` for a nil `any`, and `0001-01-01T00:00:00Z`
for a zero `time.Time`. Where a time can be missing from a reply, make the field a `*time.Time` with `omitzero`, so that it is
left out. Ask the user before you change the type of a field.

- **Tests that compare the JSON of a reply:** `go vet` does not find them. The tests at the end of the upgrade do.
- **Pages and scripts that check whether a field is there:** look at those that call the microservices, for a check such as
  `reply.items === undefined`, `'items' in reply` or `reply.items ? ... : ...`. An empty list is true in JavaScript.

  ```bash
  grep -rnE --include='*.js' --include='*.ts' --include='*.html' --exclude-dir=vendor --exclude-dir=node_modules --exclude-dir=.claude \
    'fetch\(|WebSocket\(' .
  ```

### 3. Make `Temperature` a Pointer (Grep-Guided)

`Temperature` of `llmapi.ChatOptions` and `llmapi.TurnOptions` is a `*float64`, so that a temperature of 0 reaches the
provider.

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\bTemperature\b' .
```

- `Temperature: 0.5` becomes `Temperature: new(0.5)`, and a variable `t` becomes `new(t)`.
- Where a 0 meant the default of the provider, such as in a config, set the field only if the value is not 0. If the code does
  not tell whether a 0 was meant as a temperature, ask the user.
- Code that reads the field checks it for `nil` first.

### 4. Check the `dv8` Tags (Grep-Guided)

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'dv8:"' .
```

**On a pointer to a string, a number, a bool, a `time.Time` or a `time.Duration`:**

- `default` replaces only `nil`, where it also replaced a zero that was given.
- `notzero` refuses a pointer to a zero as well as `nil`. Use `notnil` if a zero is accepted.
- `val` constraints apply to a zero that was given, such as a 0 with `val>=5`.

**On other fields:**

- `notzero` on an array of a fixed size, or on an `any`, is now enforced.
- `NaN` fails every `val` constraint other than `!=`.
- `tolower` and `toupper` also change a `default`: `tolower,default=US` gives `us`.

**Tags that are now refused,** which keeps the microservice from starting. Replace each with a `Validate` method, or do the
work in the handler:

- `key trim`, `key tolower`, `key toupper` and `key default=`, since a key of a map is not changed
- More than one `on` in a tag or more than one `delegate` in a struct, and an `on` after `each` or `key`
- `len` on an `any`
- A `default` that does not fit the type of the field, such as `default=300` on an `int8`

### 5. Name the Interrupts of Workflows (Grep-Guided)

Skip this step if the project has no workflows. The section "Subgraphs and Interrupts" of `.claude/rules/workflows.txt` has the
rules that the new code follows.

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude \
  '\.Interrupt\(|\.Resume\(|MockResume\(|InterruptPayload|InterruptRequested|StoppedTaskName' .
grep -rnE --exclude='*.go' --exclude-dir=vendor --exclude-dir=.claude --exclude-dir=.git --exclude-dir=node_modules \
  'foreman\.core(:444)?/resume|interruptPayload|stoppedTaskName' .
```

- **`flow.Interrupt` takes a name first.** Pass `""`, which generates a unique one and is always safe. Choose a name only if
  something outside the flow has to know it in advance.
- **`Resume` of `foremanapi` takes the name after the flow key,** and the key is that of the flow whose task asks, which can be a
  subgraph. `Interrupts` returns both:

  ```go
  interrupts, err := foremanapi.NewClient(svc).Interrupts(ctx, flowKey)
  // ...
  err = foremanapi.NewClient(svc).Resume(ctx, interrupts[0].FlowKey, interrupts[0].Name, resumeData)
  ```

  If several branches can wait at once, choose the interrupt that the answer is for by its `TaskName` or its `Payload`, and ask the
  user if the code does not tell. If a page shows the question, have it send the name along with the answer, so that a second
  click does not answer the next question. A second answer to the same interrupt is a `409`.
- **`InterruptPayload` of a `FlowOutcome` is gone,** and the `State` of an interrupted flow is empty, also for `SnapshotAndParse`,
  `AwaitAndParse` and `PollAndParse`. Read the `Payload` that `Interrupts` returns, and call `Step` with its `StepKey` for the state
  that the task saw. `InterruptPayload` of a `FlowStep` stays.
- **`StoppedTaskName` of `FlowSummary` and `Query` is gone.** `History` shows which steps failed, and `Interrupts` which tasks wait.
- **`InterruptRequested` of `workflow.RawFlow`** returns the name before the payload.
- **A mock of `Resume`** takes the name too, and a test in which a flow waits needs one of `Interrupts` if it mocks the foreman.

`go vet` finds all of these other than a read of the `State` of an interrupted flow. It does not find the next two either, which fail
the step or the flow when they run:

- **A task that calls `flow.Interrupt` or `flow.Subgraph` a second time in one run,** a typed `NewSubgraph(flow)` client included.
  The second call used to return the first result again, and is now an error. Keep the result in a variable, or move the
  second question or child to a task of its own.

  ```bash
  grep -rnE --include='service.go' --exclude-dir=vendor --exclude-dir=.claude '\.Interrupt\(|\.Subgraph\(|NewSubgraph\(' .
  ```

- **A graph in which a branch of a fan-out ends at a task without transitions,** or in which the name of the graph or of a task
  contains a `|`. It is refused when a flow is created. Give the task a transition to the fan-in.

### 6. Correct Declarations That Are Now Refused (Grep-Guided)

```bash
grep -rn --include=definition.go --exclude-dir=vendor --exclude-dir=.claude -A8 'define\.Metric{' .
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '//[^/ "]+:127\b' .
```

- **A `define.Metric` without an `OTelName`** makes `genservice` fail. Such a metric recorded nothing. Give it a name in snake case, such
  as `myapp_orders`, without a `_total` suffix.
- **A subscription to port `:127` of another host,** such as `//other.host:127/path`, keeps the microservice from starting. Only the
  replicas of a microservice can call that port, so nobody could call the endpoint. Remove it, or ask the user which port was meant.
  A route such as `:127/path`, on the microservice's own host, is fine.

### 7. Tell the User

Tell the user, as far as it applies to the project:

- **The databases of the foreman need statements that are run by hand,** if the project keeps them, in a maintenance window: stop
  every microservice, run the statements under "Upgrading" in the
  [release notes of Dwarf v0.25.0](https://github.com/microbus-io/dwarf/releases/tag/v0.25.0) for their database on every shard, the
  tables of the archive included, and start the new version. The foreman does not check that they were run. Flows that are open, or
  that wait on an interrupt, continue after it. In `LOCAL`, delete `shard_1.local.sqlite` and the files beside it instead, if its
  flows are not needed.
- **The `Shards` config of `foreman.core`** takes the names `index`, `dsn`, `maxConnections`, `weight` and `cordoned`, in that exact
  case. Look for it in the `config.yaml` files of the project, and ask the user to check the values that are kept elsewhere. A value
  written with names such as `"Index"` or `"DSN"`, which v1.54.0 and v1.55.0 required, keeps the foreman from starting.
- `ListClosed` of the foreman can return more flows than `Query.Limit`, by a few hundred on a busy system. Cut the result where the
  limit matters.
- The OpenAPI documents list the fields of the replies as required, other than pointers. A `notzero` list or map is no longer described as having
  at least one element, since `dv8` accepts an empty one. Use `len>0` for one that must not be empty.
- Clients outside the application get the fields that were missing from the replies when they were zero. One that refuses a
  field that it does not know needs a change.
- A microservice in `PROD` refuses a NATS server that does not offer TLS at every connection, and not only at startup. In `LAB`, one with
  a `nats://` URL logs a warning: use a `tls://` URL to require TLS there.
- During an outage of NATS, a request fails at once with a `503` marked `undelivered`, where it used to be sent once NATS was back.
- Metrics can gain labels, since attributes of any type are now recorded. Check the queries and alerts that rely on the exact set.
- `gencreds` no longer takes a call for one of a microservice because the code is in its directory. If a helper there keeps
  the microservice in a field or a variable whose type is an interface, its calls get a warning and no permission, so they
  would fail in production. Run
  `go run github.com/microbus-io/fabric/cmd/gencreds --bundle main/main.go --check`, and resolve the warnings as
  `.claude/rules/acl.txt` describes.
