# cmd/genservice

Generates a microservice's boilerplate from a single typed source of truth: the `*api/definition.go` file. From
that one file genservice emits five artifacts:

- `*api/client.go` - the client proxies (`Client`, `MulticastClient`, `Executor`, `Subgraph`, `MulticastTrigger`,
  `Hook`) and their marshaling helpers.
- `intermediate.go` - the `ToDo` interface, `NewService`/`Init`/`NewIntermediate`, `Subscribe` wiring, `doXxx`
  marshaling, config/metric/ticker registration, and inbound hook wiring.
- `mock.go` + `mock_test.go` - the mockable `Mock` and a smoke test that calls each of its methods.
- `manifest.yaml` - the derived navigational view of what the microservice exposes.

Beyond those five fully-generated artifacts, genservice edits two hand-written files in place. In
`service.go` it syncs the godoc of each existing `*Service` handler to its feature's description and
scaffolds a placeholder handler for any feature that has none (see Syncing handler godoc and Scaffolding
handlers below). In `service_test.go` it scaffolds a placeholder test for any feature that has none (see
Scaffolding feature tests below). All three edits are append-or-sync only: a hand-written body is never
rewritten.

genservice is the sole generator of a microservice's boilerplate. The housekeeping skill runs it; every
microservice authors a `definition.go` and genservice produces everything else.

## The pipeline: parse once, project many times

`extract.go` parses every non-test `.go` file in the api package into one `service` model: the api package name,
the `Hostname`/`Name`/`Version`/`Description` consts, the ordered list of `feature`s (one per `define.*` var), the
In/Out and domain `struct`s, and each file's imports. Every emitter is a pure projection of that one model,
so the five outputs cannot drift from each other - they are computed from the same tree in a single pass.

A `feature` keeps the var's raw keyed fields as `map[string]ast.Expr` (`attrs`) plus the godoc and the resolved
In/Out type names. Keeping the raw AST expressions lets each emitter render exactly what it needs without the
extractor having to anticipate every consumer.

### Literals only

Field values in `definition.go` must be statically resolvable by AST walking: constant literals, struct composite
literals used as type carriers (`In: GreetIn{}`), `define.*` constants (`define.None`), and cross-package
references (`Source: srcapi.OnRegistered`). There is no `go/types` pass and no evaluation. This is the price of
keeping `definition.go` a declarative spec rather than code with logic, and it is why the `define` package models
config and metric value types as explicit type carriers (`Value: int(0)`) instead of inferring them.

The attribute readers (`attrString`, `attrBool`, `stringSlice`, `metricKind`, `loadBalancingValue`,
`carrierTypeName`) are the sharp edge of this rule. Each returns its zero value for a form it does not recognize, so
a field backed by a named constant would be generated as if it were unset: `RequiredClaims: myGateConst` walks to an
`*ast.Ident` that `attrString` returns as `""`, leaving the endpoint *ungated*; a `Validation` const drops the
config's validation rule from both the manifest and `cfg.Validation`; and a `Secret` const leaves the config
unmarked, so its value is logged and a deployed connector does not refuse an unencrypted transport for it.
`validateAttrs` therefore checks every field a reader consumes against the forms that reader recognizes, and
`parseService` rejects a mismatch before anything is written, naming the feature and field:

- a string literal for `Method`, `Route`, `RequiredClaims`, `Default`, `Validation`, `OTelName`, `TimeBudget`, and
  `Interval`;
- `true` or `false` for `Secret`, `Callback`, `Manual`, and `Observable`;
- `define.Default`, `define.None`, or a string literal for `LoadBalancing`, and `define.Counter`, `define.Gauge`, or
  `define.Histogram` for `Kind`, which a metric must declare, or the string each stands for (`"counter"`, `"gauge"`,
  `"histogram"`), since `Kind` is a plain string and the constants are untyped;
- a slice literal of string literals for `Tags` and `Labels`, and of numeric literals for `Buckets`, or `nil`, which
  leaves the field unset as omitting it does; a histogram needs at least one bucket, since the connector refuses to
  describe it without one;
- a type carrier for `Value`, or a bare literal, which has the type Go gives it (`0` an `int`, `0.0` a `float64`, `""` a
  `string`, `false` a `bool`), since its kind is in the syntax. A config without a `Value` is a string and a metric
  without one an `int`. A metric's value is a predeclared integer or floating point type or a `time.Duration`, and no
  type of the api package, so that the recorder converts it without knowing what it is declared over. A config carries
  no predeclared type other than `string`, `int`, `float64` and `bool`: `buildConfig` takes any type outside the scalars
  for a JSON config, so an `int64(0)` would generate a config that no value passes. The skills still set `Value` every
  time, so that the type is explicit. A carrier written as a call must convert to a type (`validateConversion`, run
  before imports are resolved): to a predeclared type or a type the api package declares, when the name is bare, and
  never to a pointer. `carrierTypeName` takes the called name as the type, so `new(int)` or a function of the package
  would otherwise generate code that refers to a type named `new`.

Every string literal, the `Hostname`, `Name` and `Description` consts included, is unquoted with `strconv.Unquote`
(`stringLitValue`), as the compiler reads it: a raw string literally, and an interpreted one unescaped. A quote
character inside the literal is part of the value. `definition.go` is Go, not YAML, so there are no extra quotes to
strip, and trimming them would cut a value that ends in one and leave its escapes unprocessed. `gentopology` and
`gencreds` read string literals the same way.

A feature that subscribes to a route (a function, web handler, task, workflow or outbound event) must set `Route`, and
`Method` to one of the methods `sub` accepts or `ANY`. Neither is defaulted, though `sub.NewSubscription` would
default them, because `definition.go` has more readers than the subscription: the `URL` methods of `define`, the
generated client and manifest, `gencreds` and `gentopology` each take the route as written, and a default would have to
be repeated, and kept in step, in every one of them.

A `RequiredClaims` that `sub.RequiredClaims` cannot parse is refused, since the microservice would fail to start with it.

An outbound event takes no `RequiredClaims`, `TimeBudget` or `LoadBalancing`, which `define.OutboundEvent` does not
have: each sink sets its own on its inbound event, and the event takes the deadline of the context that fires it.
`validateAttrs` names the field, since genservice reads `definition.go` before the compiler would.

A method may be written in any case, as `sub` and `pub` accept it, and the code that compares one uppercases it first:
the generated client, `webShape`, `httpx.MethodWithBody` and `gencreds`. The manifest shows it as written.

`Host` is not checked: it is idiomatically `Host: Hostname` (an `*ast.Ident`), and genservice ignores the per-feature
`Host` attr entirely, using the microservice's `Hostname` const instead. `Source` is checked where it is resolved.

`In` and `Out` are checked by `validateCarriers`. A function, task, workflow and outbound event must set both, each
to a literal `X{}` of a struct declared in the api package as `type X struct {...}`, with no anonymous members, and
named after the feature: `FooIn` and `FooOut` for `Foo`.
genservice reads a carrier's fields from the struct declarations it collects (`collectStructs`), without
type-checking, so it would not see the fields of any other form and would generate the feature with no inputs or
outputs: a struct of another package (`In: time.Time{}`), an alias (`type FIn = otherapi.Req`), a type defined over
another (`type FIn otherapi.Req`, whose fields are not in its declaration), a pointer or a call (`&FIn{}`), and an
omitted carrier. An anonymous member's fields are not flattened into the feature's arguments, so they would be
dropped the same way. The rule also keeps a microservice's arguments its own: another package's struct could change
without the microservice's contract noticing. A feature with no inputs sets an empty struct, which every scaffolding
skill writes. The naming makes each struct one feature's, so two features cannot share one and couple their contracts,
and it lets generated code and the docs name a feature's arguments from the feature alone. The emitters still use the
declared names rather than rebuilding them from the feature's.

A feature is declared in one form, `var X = define.<Kind>{...}` at the package level. `collectFeatures` refuses a file
that mentions a kind in any other way, such as a pointer, two features in one var, a declared type or a function that
returns one, and `checkDefineImport` refuses an alias on the `define` package. Such a declaration compiles, so skipping
it would leave the feature out of the generated code and the manifest without an error. The check looks for the mentions
that are not in the form, rather than for the other forms, so that it needs no list of them.

A feature's name is checked next: every `var X = define.<Kind>` must be an exported identifier. It names the handler,
the `MARKER`, and the `define` var that generated code in the service package refers to (e.g. `sub.At(svcapi.X.Method,
...)`), so it is PascalCase like every feature the scaffolding creates. The rule covers every kind, also those whose
generated code would compile unexported, such as a ticker, for one convention. Right after it, the declaration's `Name`
field must be a string literal equal to the var's name (the `define` package's `CLAUDE.md` explains the field).
genservice only checks it, and never writes it into `definition.go`. Generated code never writes a feature's name as a
string: it names each feature by `svcapi.X.Name` wherever it registers, reads or sets it (`Subscribe`, `StartTicker`,
`DefineConfig`, the config getters and setters, and the graph of a workflow's mock and its scaffold in `service.go`),
and the generated hook names its subscription `X.Name` after the source event. An inbound event must therefore be named
after its source event, which `parseService` checks right after the `Name` field, so that the sink's `Name` is the name
of its subscription (the `define` package's `CLAUDE.md` explains the parity). No feature may be named `OnStartup` or
`OnShutdown` (`lifecycleNames`), the methods of the `ToDo` interface and the `Mock` that the lifecycle callbacks take.
That includes an outbound event, whose sinks are named after it, and a sink of an event of that name is told to have the
source rename it, rather than to rename itself after a callback.

A config may not take the name of one of the connector's own properties, such as `Plane` or `ID`
(`connectorConfigNames`). Its generated getter and setter have the connector's signatures, so they hide the connector's
methods without a compile error: with a config named `Plane`, the application's `SetPlane` sets the config and leaves
the microservice on another plane. Do not extend the list to every name of the connector or of the generated code: a
collision normally fails to compile, which tells the agent to rename the feature.

### Durations are strings

`TimeBudget` and `Interval` are duration strings (`"5s"`, `"1m30s"`), string literals like `Method`, so a value cannot
be computed by a function or a constant. `validateDurations` parses each with `time.ParseDuration` and rejects a value
it cannot parse or that is not positive, and a ticker without an `Interval`; an empty `TimeBudget` declares
none. The manifest shows the string as written. Generated code writes the parsed value as Go
(`goDuration`): a count of the largest unit that divides it exactly (`"90s"` is `90 * time.Second`, `"1.5s"` is
`1500 * time.Millisecond`), or the bare unit for a count of one (`"1s"` is `time.Second`).

Do not make them `time.Duration` expressions: copied into `intermediate.go`, they make the generated code
depend on how the api package names the time package, and showing them in the manifest takes an evaluator of Go's
typed constant arithmetic, which a `go/constant` evaluator got wrong (`time.Duration(1) / 2.0 * time.Second` rendered
`500ms`; Go computes `0s`). They are parsed at generation rather than at run time: genservice reads the literal
anyway, so a bad value fails before the code builds, and `sub.TimeBudget` and `StartTicker` keep their
`time.Duration` parameters. Nothing at run time reads a `define` var's duration; only generated code uses it.

## Generated code refers to the define var's values

Generated code reads a feature's values from its `define` var, as `svcapi.X.RequiredClaims`, `.LoadBalancing` (a custom
queue), `.Tags`, `.Default`, `.Validation`, `.OTelName` and `.Buckets`, like `.Name`, `.Method` and `.Route`, rather
than copying them into Go literals. Every replica in a process passes the same `Tags` and `Buckets` slices, so what
receives them must not modify them. A value may therefore hold any character, a quote or a backtick included, and the
generated code cannot drift from `definition.go`. genservice still reads each value, to decide which options to write
and for the manifest.

A feature's godoc is not in its var, so it is copied, into a raw string literal (`sub.Description(`...`)`,
`cfg.Description(`...`)`, the metric describe calls) and into the `/* */` godoc of its handler in `service.go` and of
the methods that `client.go` and `intermediate.go` generate for it (`docComment`), one-line descriptions included, as
they are, so that a description reads the same wherever it is copied. A backtick would close the literal early, and a
`*/` the comment, each surfacing only as an opaque `format.Source` parse error, so `parseService` rejects both with a
message naming the feature. The `service_test.go` scaffold quotes a feature's `RequiredClaims` inside a `/* */` HINT, so
it writes a `*/` in them as `* /`.

## Why text/template for the Go files but a hand emitter for YAML

`client.go`, `intermediate.go`, `mock.go`, and `mock_test.go` are rendered from `//go:embed`-ed `.txt` templates
(`templates/`), then run through `format.Source` (gofmt). Go is gofmt-normalized afterward, so the templates only
have to be *valid* Go, not *pretty* Go: alignment, import grouping, and spacing are all fixed by gofmt. Templates
keep the code skeleton readable as code rather than buried in string concatenation.

`manifest.yaml` is emitted by hand in `manifest.go` instead. YAML has no gofmt to lean on: key order and block-scalar
formatting have to be exactly right in the emitted bytes. A blank line inside a block scalar, such as the break between
two paragraphs of a description, is written without indentation, so no line ends in whitespace. A literal block does not
keep every value, such as one whose first line is indented or that ends in a line break, so `writeManifestKV` reads each
block back and writes the value quoted if it differs. The microservice's description is trimmed, as a feature's godoc
is, while a config's default is written as it is, since its whitespace may matter. A custom emitter with deterministic
key order per section is more predictable than `yaml.v3`, which reorders keys and mixes single and double quotes.
Quoting is left to `yaml.v3` all the same (`manifestScalar`): a value is written bare when `yaml.v3` writes it bare, and
otherwise in its double-quoted style, so every value reads back as the string it is. Do not replace it with a
hand-written list of the characters that need quoting: such a list misses some, such as a leading `#`, which YAML reads
as a comment, and the escaping of control characters.

Do not embed Go (or YAML) source as string constants inside the `.go` emitters. Code skeletons live in the `.txt`
templates; the emitters build the data model and compute the small fragments (signatures, import sets) that the
templates interpolate.

## Type qualification: the `apiPkg` opt-in

In/Out struct fields are declared in the api package. `client.go` lives in that same package, so it refers to a
domain type by its bare name (`Pet`). But `intermediate.go` and `mock.go` live in the *service* package one level
up, where the same type must be written `svcapi.Pet`.

`featureView` carries an `apiPkg` field that is empty for the client (bare types) and set for the intermediate and
mock (qualified types). `Params()`/`Returns()` run field types through `qualifyTypes`, which prefixes a bare,
non-builtin identifier with `apiPkg` while leaving already-qualified selectors (`time.Time`,
`*errors.TracedError`) and builtins alone. Inbound-event views qualify with the *source* package alias instead,
since an inbound handler's parameters are the source event's types.

A field type is rendered by `exprString`, which writes the type forms that generated code can use: names, pointers,
slices, arrays, maps, generic types and the empty interface. It writes any other, such as an anonymous struct or an
interface with methods, as the name of its AST node, which `resolveAll` rejects with a request to declare a named type.
An array's length is written in decimal, since `qualifyTypes` would read the letters of `0x20` as a type's name.

## Package names in copied code

The types genservice copies from the api package, In/Out field types (a source event's, for an inbound event) and
config and metric value types, name packages, and every generated file must import those packages under the same
names. genservice does not load packages, so it takes a package's name by convention (`pathPackageName`): the last
element of its import path, or the element before a major version element (`math/rand/v2` is `rand`,
`github.com/golang-jwt/jwt/v5` is `jwt`). An alias is taken as written. A package whose name differs from the one its
path suggests (`go.opentelemetry.io/proto/otlp/trace/v1` declares `v1`) is imported under an alias in the api package,
as `.claude/rules/microbus.md` asks.

`resolveAll` resolves each package qualifier of a copied type in the file that declares it, to an `importRef`: the
name, the path, and whether the api file aliased it. There is no package-wide name map, so two files that give one
name to different packages each keep their own meaning. A qualifier that no import of its file binds, by alias or by
the name its path suggests, fails generation with a message asking for an alias, and so does one that the paths of
two imports both suggest. Any other wrong guess surfaces as a compile error in a generated file, and the agent fixes
it with an alias in `definition.go`. The design solves the common case by convention and keeps the fix for the rest
in a file the agent may edit: a DO-NOT-EDIT file is never what blocks it.

The convention can be fooled without a compile error in one case, which is accepted rather than engineered around:
two packages, imported bare by files whose copied types use them, that each declare the other's path element
(`example.com/limits` declaring `flags`, `example.com/wire` declaring `limits`). The guesses then cover each other,
and the generated code compiles against the wrong types. Establishing names exactly, by reading package clauses from the
module and from `GOROOT` and by elimination across files, is too much machinery for a case that an alias fixes.

The name `time` is reserved for the standard time package. `checkTimeImports` rejects an alias on `"time"`, an alias
`time` on another path, and a bare import of another package whose path ends in `time`. Generated code imports `time`
in several places and relies on it, and with the rule a `time.Duration` in the api package is the standard type,
which is how a duration config is recognized (`buildConfig`). The generated `client.go` is checked like any file of
the api package. One that genservice writes passes, since its imports are those of the api files, which pass, and
the framework's own. One left by an earlier genservice can fail, with a bare import of a path ending in `time` copied
from a `definition.go` that has since been fixed, and would then block its own regeneration: the upgrade's
migration tells the agent to delete it and regenerate.

Each emitter collects the references of what it renders in an `importSet`, one import per name and path, written with
its alias when the api package aliased it, with the framework's own imports added by path. A redundant `time "time"`
is the same import as the generated `time`, written with its alias. genservice does not check for two packages under
one name in a generated file, or for a package whose name a local of the generated code hides (an api package named
`svc`): the compiler reports both, and the agent fixes them by renaming in `definition.go`. The generated code reads
and writes JSON only through `httpx`, with `httpx.MarshalPayload` and `httpx.UnmarshalPayload`, or `pub.Body`. Do not
have it import `encoding/json` or `encoding/json/v2`: an api package may import either as `json`, such as for a
`json.Number` field, which `client.go` then imports too, and a second `json` would not compile.
`featureRefs(svc, kinds)` takes a `kinds` filter because the emitters render different feature subsets, and an import
that no emitted code uses is a compile error in a file the agent may not hand-edit:

- `client.go` renders the In/Out of *every* feature, so it passes `nil` (all kinds). An outbound event's field
  types reach `client.go` through its `Trigger`, and an inbound event's through its `Hook`.
- `intermediate.go` writes the field types into handler signatures only for functions and tasks, so it passes
  exactly that set. A web handler has no In/Out, and a workflow's handler returns its graph, its In/Out appearing
  only as api types (`sub.Workflow(svcapi.FlowIn{}, svcapi.FlowOut{})`). An outbound event has no handler in
  `intermediate.go` (it is fired from the `Trigger` in `client.go`). Pulling the field types' packages of any of
  those into `intermediate.go`'s imports would leave an unused import - e.g. a workflow with a `netip.Addr` input
  would import `net/netip` into an `intermediate.go` that never references it, which the aliased fixture pins.

Inbound events are a third case: an inbound handler's parameters are the *source* event's types. `inboundView`
returns the source package's reference, resolved in the sink's declaring file, and the source fields' references,
resolved in the source package's own files. The mocks and the `service.go` stubs carry the references of the fields
they render and the package that qualifies their bare types (the api package, or the source package for an inbound
event), which they import when the rendered signature uses it.

A recorder takes the metric's declared value type and records a `float64`. A `time.Duration` is recorded in seconds,
the unit that Prometheus and OpenTelemetry expect and the one the framework's own metrics and the skill's buckets use.

`intermediate.go` also renders a config getter and a metric recorder, whose value types import their packages
through their references, and it imports `time` when it writes a time budget, a ticker interval, or a duration
config.

## Struct-valued configs

A `define.Config` value carrier is usually a scalar (`string("")`, `int(0)`, `time.Duration(0)`), but it may be an
api-package struct (`Value: RetryPolicy{}`) for a configuration knob whose shape is structured. The config value is
always stored as a string in the connector, so a struct config is just `cfg.Validation("json")` over a JSON-text value;
the typed accessor does the marshaling. `configView` carries both the raw `Type` (a scalar name or the bare struct
name - used by the scalar getter switch and the manifest signature, which documents the api-level contract unqualified)
and `GoType`, the same type qualified for the service package via `qualifyTypes` (`RetryPolicy` -> `svcapi.RetryPolicy`,
scalars unchanged). The generated getter (`func (svc *Intermediate) Retry() (value svcapi.RetryPolicy)`) reads
`svc.Config`, decodes it with `httpx.UnmarshalPayload` (swallowing the error to a zero value the same way the scalar
getters swallow parse errors), and runs `dv8.Validate` over the result to apply normalizing directives (`default=`,
`trim`); the setter encodes it with `httpx.MarshalPayload` and `errors.Trace`s a failure. The registration also wires a
`cfg.Validator` closure that unmarshals the raw string into the carrier type and runs `dv8.Validate`, so the connector
rejects a value that is not a `RetryPolicy` (or that fails its dv8 tags or custom `Validate` method) before it is
committed - the getter can therefore keep swallowing errors, because an invalid value never reaches it. A struct
config's declared `Validation` may only be `json` or `optional json` (or empty); emitIntermediate rejects anything else.
The empty value of an `optional json` config fails to decode and leaves the zero struct, which `dv8` fills, so the
getter reads it as `{}`. The struct type lives in the api package, or in another package that `definition.go` imports,
such as `url.URL`, but not in the service package, which imports the api package and would close an import cycle - which
is exactly what lets a test in the service package name `svcapi.RetryPolicy{...}` and call the typed setter. `httpx`,
`strings`, `errors` and `dv8` are added to `intermediate.go`'s imports only when a non-scalar config is present.
`mock.go` is unaffected (a config surfaces there only as its `OnChanged` callback, which carries no value type).

A config whose type is an alias that the api package declares takes the type the alias stands for (`resolveAlias`), so
`type Region = string` is a string config and not a JSON one. An alias of another package's type, other than
`time.Duration`, keeps its name, since `intermediate.go` would need that package's import to write the type itself.

## Config callbacks and metric observers are registered with their feature

A config declared with `Callback: true` passes its `OnChanged<Name>` method to its own `DefineConfig` with
`cfg.OnChanged`, and a metric declared with `Observable: true` passes its `OnObserve<Name>` method to its own describe
call with `mtr.OnObserve`. The connector then calls each one on its own and knows which one failed: it calls a failed
config callback again at the next refresh (the connector's `CLAUDE.md` explains the refresh), and logs a failed
observer with its metric's name. A generated dispatcher that called the callbacks of the changed configs in turn would
stop at the first failure and leave the connector unable to tell which config's value was not applied, and one that
ran every observer would report one error and one duration for all of them.

## Named string configs

A config whose `Value` is a type the api package defines over `string`, such as `PortsStr("")` for
`type PortsStr string`, is a named string config (`isNamedString`, which reads the declaration that `collectStructs`
records in `nonStructs`). Its value is stored as the plain string it always was, so
values already deployed are unaffected. The registration wires a `cfg.Validator` that converts the raw string to the
type and runs `dv8.Validate` over it, which calls the type's `Validate()` or `Validate(ctx)` method: that is how a
check that no validation rule can express, such as parsing a list of ports, rejects a value before it is committed.
The getter returns the type and the setter takes it. The type is recognized by its declaration rather than by the form
of its carrier, so a struct config is still told apart by its composite literal. A named string config may declare a
validation rule of its own beside the method, unlike a struct config, whose rule can only be `json`. The skills name
the type after its config with a `Str` suffix (`PortsStr`), in a file of its own, with a `String()` method for the plain
text and its parsing as a method that `Validate` calls. genservice does not enforce the name, since two configs may
share one type. `testdata/svc`'s `Region` config, of type `RegionCode`, pins the generated code.

## Input validation via dv8

The `marshalFunction` helpers (one in `intermediate.go` for functions, one in `client.go` for inbound-event hooks) and
the task `doXxx` handlers run `dv8.Validate` over the decoded In struct before invoking the handler, so dv8 tags and
`Validate` methods on api types are enforced at the trust boundary. dv8 stamps the HTTP status on its own errors (400
for invalid input, 500 for a malformed directive - a bug in the tags, not the input), so the generated code propagates
with a plain `errors.Trace` and never branches on the error kind. Tasks are included because a workflow's state is a
cross-service contract: its fields are populated by the workflow's caller, by LLMs, and by tasks hosted in other
microservices, so a task's declared inputs are a boundary, and a violated contract fails the flow at the offending step
rather than propagating garbage. For the same reason, a task handler, and the synthetic task of a workflow's mock,
answer a state field that does not decode into its In field with a `400`: decoding leaves such a field zero, and
a handler that ran on it would take a mistyped value for an absent one. Mocks inherit the validation because `Mock`
routes through `NewIntermediate`. Out types are deliberately not validated: dv8 mutates (`default=`, `trim`), and
outputs are produced by trusted code.

`NewIntermediate` also wires a `Connector.Init` that calls `dv8.Compile` over every function In type, task In
type, and inbound event's source In type (one `// MARKER: <Feature>` per line), so a malformed directive fails
the microservice at startup rather than mid-request. Web handlers are raw and have no In struct.

## Task and workflow arguments are state fields

A task's In and Out structs, and a workflow's, are views of the flow's state: the task `doXxx` handler `Parse`s the
In struct out of the state, and writes each output back with its own `flow.Set(jsonName, &out.Field)`. The workflow
mock's synthetic task does the same with the handler's results, and the Executor's `marshalTask` applies the In
struct to the carrier with `state.Apply(workflow.ChangesOf(...))`.

The task handlers and the workflow mock decode the request through `workflow.RequestCarrier` and encode the reply
through `workflow.ResultCarrier`, so the reply carries only the task's changes and control signals, not the state
the foreman already holds. The Executor's `marshalTask` plays the foreman's part in tests: it sends the request
carrier, reads the result carrier, and applies the returned changes to the state it sent, so the `out` it parses
and the `WithOutputFlow` flow hold the task's outputs. Each replaces its field, as it does in a flow.

The outputs are written field by field rather than by marshaling the Out struct whole, so that each output has its own
error from `Set`, such as for a value that does not marshal. A returned zero reaches the state like any other value. A
pointer is passed so that a `MarshalJSON` with a pointer receiver is honored; `Set` marshals whatever it is given, and a
value passed through `any` is not addressable.

Because each field is read and written on its own, a struct-level encoding rule does not apply, so `parseService`
rejects what would silently misbehave: a field that does not marshal to JSON (unexported or `json:"-"`), which the
state can never carry; the `,string` option, which only an enclosing struct's marshal honors, so the state would hold
a bare value that the In struct then fails to parse; and a JSON name that is not a valid state field name
(`workflow.IsValidFieldName`: an ASCII letter or underscore, then ASCII letters, digits, underscores or hyphens),
which the engine refuses to write.

## The request body is released before the handler runs

The same three generated marshalers set `r.Body = http.NoBody` immediately after decoding, before dispatching to
the handler. By that point the payload has been fully decoded into the In struct (or the `workflow.Flow`), so the
inbound buffer is dead weight for the whole duration of the handler - which for an LLM call, a database query, or
a slow downstream is far longer than the decode. Holding it makes a microservice's resident memory a function of
how long its own handlers run, multiplied by concurrent requests.

The connector cannot do this itself. It hands the handler an `*http.Request` and has no idea when, or whether, the
body has been consumed: a web handler may read it at any point, or stream it, so the framework must leave it
intact. Only the generated marshaler knows the body has been fully decoded and will never be read again, which is
why the release lives here and not in `subscribe.go`. Web handlers are raw and are deliberately not touched.

Measured over both transports with 64 concurrent 512KB requests parked in the handler, receiver-side retention
falls from ~100% of the bodies in flight to ~1%. The bytes really are freed rather than merely unreferenced by one
alias: `onRequest`'s handler goroutine captures the `transport.Msg`, but Go's precise liveness drops it once
`handleRequest` stops using it, and `httpReq.WithContext` has already shallow-copied the request by the time the
handler sees it, so the copy's `Body` field is the last root.

`http.NoBody` rather than `nil` because a nil `Body` panics anything that later reads or closes it, which is
exactly the failure the connector's own release path hit on the short-circuit transport.

## Hook callbacks keep their state per delivery

`Hook.<Event>` registers a callback that the connector runs once per delivery, on as many goroutines as there are
deliveries in flight, long after the registration method has returned. Anything the callback captures from the
registration is therefore shared by every delivery, so it captures only what is read-only (the handler, the route, the
options) and declares its `in`, `out` and `err` inside, returning `marshalFunction`'s result directly. The
registration's named `err` return must not be assigned from inside the callback: when it was, concurrent deliveries
raced on it and could return each other's errors. `TestEventSource_OnAllowRegister` fires concurrent deliveries with
distinct errors and checks each response's own, which catches a regression under `-race`.

## Each multicast response gets outputs of its own

`marshalPublish` decodes the replies of a multicast one after another into one output struct, and the generated method
gives each response a copy of it. The struct is zeroed before each reply is decoded, since decoding
merges into what the struct holds: a map would keep the keys of the reply before it, and a field that a reply lacks, such as
one that a browser sends, its value. It is zeroed again before an error is passed on, so that an
error's response returns zero outputs rather than those of the previous reply or of a partial decode. An error that a
responder returned also carries its reply as `HTTPResponse`, whose frame names the responder.

## Derived proxies share no option list

`WithOptions` on every proxy builds a new option list with `slices.Concat` rather than `append`ing to the receiver's.
Proxies are values that callers derive from one another freely, and `append` writes into the receiver's backing array
when it has spare capacity, so two proxies derived from the same parent could share that array and each overwrite the
option the other added last. `ForHost` and the other copies may share the parent's list, since nothing writes to it.

## Every published request ends with `pub.Confine`

Each request a generated proxy publishes (functions, web handlers, tasks, outbound events) passes
`pub.Confine(method, host, route)` as its last option, after `pub.Options(opts...)`, so the caller's `WithOptions`
cannot take the request to another host, port, method or path than the endpoint's.
It must stay last, since it checks the request as the options before it left it. The marshal helpers keep the
declared method for `Confine` (`ANY` admits any method) and send `POST` for an `ANY` function. A workflow of the
`Executor` publishes to the foreman, and is confined to its `Run` endpoint. `Hook` subscribes, so it has none.

## The Executor runs a workflow by calling the foreman itself

The `Executor`'s workflow methods post to the foreman's `Run` endpoint (`marshalWorkflow`), so that the executor's
options, such as an actor, and its host apply to a workflow as they do to a task, and a test sets up one executor for
both. The request is written out in `client.txt`, with the endpoint's URL and the JSON names of its `RunIn` and
`RunOut`, rather than made with `foremanapi.Client`: `foremanapi` links the workflow engine and every SQL driver, which
every importer of an api package with a workflow, such as each caller of `llmapi`, would then link too. A change to the
foreman's `Run` must be made here as well; the tests of the core and example microservices that run a workflow through
their `Executor` fail on a mismatch.

Do not take a foreman client from the test instead, through an interface that the api package declares. The executor's
options do not reach it, and the interface cannot have a `WithOptions` to pass them: `foremanapi.Client`'s returns a
`Client`, where Go requires the return type that the interface names.

## Feature-selective emission, conditional imports, no var guards

The client emits only the proxy types a microservice actually needs: no `MulticastTrigger` without outbound
events, no `Executor` without tasks or workflows, no `Subgraph` without workflows (it carries only workflow
methods - a bare task is not independently invocable), and only the `marshalXxx` helpers the emitted methods
call. Imports are computed in Go from the feature mix (see `buildClientModel`) and emitted conditionally, so every
import is referenced by real code. There is therefore no `var ( _ = pkg.Symbol )` guard block: such guards are
only needed when the templates import a fixed superset, which this generator does not.

genservice deliberately does not depend on `goimports` to fix up imports. `goimports` is not part of the standard
Go toolchain, so it cannot be assumed present on every machine that builds the project. Imports are computed
explicitly instead.

## Header preservation, never synthesis

No emitter writes a copyright header. Each one preserves the leading comment block of the file it is regenerating
(`existingHeader` for the Go files, `manifestHeaderOf` for the manifest), stripping any prior
`Code generated ... DO NOT EDIT` marker so it is re-emitted exactly once. A fresh file gets no header; an operator
who wants one adds it once and the generator keeps it on every subsequent run. This keeps genservice out of the
business of choosing or dating a license.

## Service-level consts live in definition.go

`definition.go` declares four consts that define the microservice's identity: `Hostname`, `Name` (the decorative
PascalCase name), `Version` (the API major version), and `Description`. The generated `intermediate.go` references
three of them, and genservice reads `Name` for the manifest and the names of the scaffolded tests:

```go
const (
    Hostname    = svcapi.Hostname
    Version     = svcapi.Version
    Description = svcapi.Description
)
```

`Description` is a `const` value rather than a doc comment for two reasons. First, a downstream project may run a
linter that forces every godoc to begin with the symbol it documents (a package doc must start `Package xxx`, a
`Hostname` doc must start `Hostname`), which makes prose-in-a-comment unusable as a clean, free-form description. A
plain string value sidesteps the convention entirely and supports multi-line text via a backtick raw string.
Second, the reference block above only compiles as const-init-from-const: `const Description =
svcapi.Description` requires `Description` to itself be a const, not a var.

`Name` cannot be derived: the package directory is lowercase (`creditflow`) and recovering the operator's intended
capitalization (`CreditFlow`) without a dictionary is lossy, so it is authored once in `definition.go`. genservice
errors if a service-directory generation finds no `Name`, `Version`, or `Description` const, rather than emitting a
file that references a missing symbol.

## The ToDo interface is generated and load-bearing

`NewIntermediate(impl ToDo)` takes an interface, not a concrete type, so the same constructor accepts both
`*Service` (production) and `*Mock` (tests). `ToDo` also doubles as the compile-time proof that `*Service` and
`*Mock` implement every handler. It is generated from the feature set (one method per function, web, task,
workflow, inbound event, ticker, observable metric, and config callback) and must stay an interface for that
polymorphism to hold.

## Manifest specifics

`manifest.go` builds the `general` block as `{name, hostname, description, package, modifiedAt}`. The decisions
behind that set:

- `name`/`hostname`/`description` come from the `definition.go` consts; `package` is computed from `go.mod` +
  directory via `importPathOf`.
- It holds nothing that is not navigational: no framework version, which no code reads, and no database or cloud,
  which `cmd/gentopology` derives itself by scanning the microservice's source code.
- `modifiedAt` is the only stateful field. `emitManifest` renders once with the prior timestamp, and if the bytes
  match the existing file it keeps that timestamp (content unchanged); only when other content actually changed
  does it re-render with the new timestamp. This render-twice dance is what makes regeneration idempotent and
  `-check` stable, since otherwise the timestamp would advance on every run.

Signatures use each field's Go name lower-cased on the first letter (`lowerFirst(goName)`) uniformly across
functions, tasks, workflows, inbound and outbound events. This preserves an `Out` suffix (`countOut`), which a
JSON tag would collapse (`count`) into an invalid or colliding Go signature, and it matches the param names of the
generated client stubs. Config signatures are `Name() (value Type)`, matching the generated getter (whose named
return is `value`); ticker signatures are `Name()`; metric signatures are `Name(value Type, label string, ...)`.
Types are left as declared in the api package (no qualification), because the manifest documents the api-level
contract.

## The mock smoke test calls the mock directly

`mock_test.go` is a generated smoke test, never edited. It installs a no-op handler for each feature of the mock and
calls the mock's method directly, with the zero In struct as its input, and calls the mock's `OnStartup` and
`OnShutdown`. It runs the code of `mock.go`, and nothing else.

Do not have it run the mock in an application and call it over the bus. The mock registers its subscriptions and
configs through the same `NewIntermediate` as the `Service`, so starting it validates the microservice's configs, and
a required config with no default fails the startup, while genservice cannot make a valid value for an arbitrary rule.
A call over the bus runs the generated marshalers, which validate the input before the mock's method runs, so a zero
input that a `Validate` method refuses fails the call with whatever status the method chose. Both depend on what the
microservice declares rather than on the generated code, and a generated test that fails for them cannot be edited.

The test keeps the mock in the field of a struct named `_local`, so that it cannot hide a package the file imports, and
each subtest declares a `_sublocal` for its `assert` and the zero In struct `in`. The inputs are the fields of that
struct (`_local.mock.Foo(ctx, _sublocal.in.Name, _sublocal.in.Count)`), the source event's for an inbound event,
rather than a local per field, which could shadow what the subtest needs: a field `Time` declared `var time time.Time`
would hide the `time` package. The short-lived results (`_graph`) stay locals that start with an underscore.

## A field's parameter name is its own

Each In and Out field becomes a parameter or result named `lowerFirst(goName)` (`CreditScore` is `creditScore`, `OK`
is `ok`) in every generated signature: the client stubs, the `ToDo` interface, the mock and the `service.go` handler.
Nothing else may take that name where the parameters are in scope, and two rules keep it so.

The locals a template declares beside the parameters start with an underscore (`_in`, `_out`, `_f`, `_w`, `_r`),
which no name derived from an exported field does. The workflow-graph mock assigns the handler's outputs into the
fields of one `_out` struct of the Out type: locals named after the outputs, even prefixed, would collide with the
mock's own locals, since an output `F` would become `_f`.

`validateParamNames` rejects the names the generated code cannot give up, by feature kind:

- `ctx` and `err`, the first parameter and the last result of every signature;
- `svc`, the receiver of every `Service` and `Mock` method, which an outbound event reserves for its sinks' handlers;
- `error` and `errors`, so a generated body can always name the type and the package;
- `t` and `assert`, the `*testing.T` and asserter of the `service_test.go` scaffold, whose example passes the inputs as
  placeholder arguments and assigns the outputs with `:=` beside them;
- `flow`, the second parameter of a task's handler and of a workflow's graph mock;
- `status` and `yield`, the fixed results of a workflow's `Executor` and `Subgraph`.

It also rejects two fields of one feature that lower to the same name, such as an `In` field `X` beside an `Out` field
`X`, or `OK` beside `Ok`, a field whose parameter name is a Go keyword (`Type` lowers to `type`) or a predeclared type
or constant (`Bool` lowers to `bool`, which then hides the type), and an unexported field, which the generated code in
the service package cannot read or write. The name of a predeclared function, such as `min`, is allowed, since no
generated code calls one where the parameters are in scope. A field renamed for any of these rules keeps its json tag,
so the wire format does not change.

`validateMagicFields` requires `json:"-"` on the magic HTTP fields (`HTTPRequestBody`, `HTTPResponseBody` and
`HTTPStatusCode`) of a function or an event. `httpx` sends them apart and encodes the rest of the struct as it is, so
without the tag a request body would also be sent in the URL, and a status code in the response body. It also refuses
an `HTTPRequestBody` with a method that has no body, such as `GET`, whose client would drop it without an error. The
checks are here rather than at run time, since the tag and the method are fixed when the code is written.

`validateOutputTags` refuses `omitzero` and `omitempty` on a field of an Out struct, since an LLM or a client in another
language could not tell a zero or an empty list from a field that is missing. A pointer must have `omitzero` instead: its
nil means that there is no value, and the OpenAPI document then describes the field as optional, where a `null` would
contradict its schema. `omitempty` is refused there too, since `encoding/json/v2` also leaves out a pointer to an empty
string or to a struct that encodes as `{}`. The rule depends on the type of the field alone and is enforced both ways,
because `omitzero` is the convention everywhere else, and an agent that adds it out of habit gets no other sign that a zero
is lost. It does not reach into domain types, which In structs share.

`validateBodyArguments` refuses an argument by the name of a field of the `HTTPRequestBody`. An LLM or an MCP client gives the
arguments of a tool side by side, where the two would be one: `PUT /persons/{key}` could not tell the key in the path from the
`Key` of the `Person`. An event is not a tool, but follows the same rule for consistency. A body that is a map or `any` has no
fields to compare, and a tool cannot set a key of it by the name of an argument.

The fields of the body are those of its struct and of the structs that it embeds (`bodyFieldNames`), found without type-checking
by following aliases and defined types, also into other packages. A field that another hides counts too, though `encoding/json`
ignores it: do not apply its rules for embedded fields here. They have many cases, and would only allow an argument that a reader
takes for a field of the body. The type can be of any package, so `parseTypes` asks `go list` for the files that are built, by
the platform and the build tags in `GOFLAGS`, and reads their types alone, since the rules that `parseService` enforces are for
api packages.

`validatePathArguments` refuses two routes that differ only in the names of their path arguments, also if their methods differ:
OpenAPI considers `/persons/{key}` and `/persons/{personKey}` identical, and does not allow both in a document.

A metric's labels become parameters of its recorder by name, so each must be a Go identifier that is not a keyword or a
name the recorder uses (`ctx`, `value`, `err`, `svc`, `float64` and the api package), listed once. Any other
predeclared name works, so a label can be named `error`, as the connector's own metrics name one. A dotted label such as
`http.method` is refused rather than renamed: the recorder would need a parameter name of its own beside the label
text, and Prometheus label names cannot hold a dot anyway.

## The mock activates its manual subscriptions

A `Mock` registers its subscriptions through the same `NewIntermediate` as the `Service`, so a feature declared
`Manual` is manual on the mock too, and the connector keeps it off the bus until something activates it. The
`Service` activates it when its resource is ready, and the mock has no resource to wait for, so it activates every
manual subscription as it starts, by the name of its declaration, `svcapi.X.Name`, and takes them off as it shuts down,
as a `Service` must, or the connector would take them off after it and log them as left active. That holds for an
inbound event too: the generated hook names its subscription after the source event, and the inbound event is named
after it. A test of an upstream microservice then reaches the mocked endpoints over the bus, in TESTING and in LOCAL.

The intermediate registers `doOnStartup` and `doOnShutdown` with the connector, which call the `ToDo`'s `OnStartup`
and `OnShutdown` and, when they are set, the intermediate's `onMockedStartup` after the first and `onMockedShutdown`
before the second. `NewMock` sets them to activate and deactivate the manual subscriptions, so the names stay in
`mock.go`, and the mock's own `OnStartup` and `OnShutdown` touch no subscription. They could not: activation and
deactivation are refused on a connector that has not started, and the generated mock test calls them directly. The
mock's `OnStartup` still refuses a deployment other than LOCAL or TESTING, and runs before the activation.

## The workflow-graph mock variant

A workflow's `Mock` cannot simply call the user's handler the way a function mock does, because callers do not
invoke the graph directly: the Foreman runtime executes its tasks by posting state to subscribed task URLs.
`MockMyWorkflow(handler)` therefore subscribes a synthetic task on `:428/mock-<kebab>-<rand>` that decodes the
incoming flow, parses the workflow's In struct, calls the typed handler, writes each of its results back with
`flow.Set`, and replaces the graph with a single transition to that task.

A workflow that is not mocked returns a nil graph without an error, as a hand-written handler also can, and the
intermediate's handler answers it with an error that names the workflow.

The random suffix comes from `math/rand/v2`. Generated code compiles inside downstream projects, which cannot import
the framework's `internal/utils`, so no template may use it (`TestNoInternalImports`).

## The microservice directory

genservice runs on a microservice directory `<x>` that holds `<x>api/definition.go` (`apiDirOf`), and on no other
directory, its api package included: the directory is the microservice, and one entry point keeps every invocation
alike. The name is taken from the absolute path, so `genservice .` works. `service.go` is not checked: without it
the generated code refers to a `Service` type that does not exist, which `go vet` reports.

There is no mode that generates `client.go` alone. An api package without a microservice has no mock for tests to
use, no manifest for agents to read and no handlers, and it would be one more shape for an agent to know. An API that
only describes what something else implements belongs in a microservice that does nothing, as `control.core` does
for the connector's `:888` endpoints.

Import paths (api package, resources, service package) are computed by walking up to the nearest `go.mod`
(`pkgresolver.FindModule`) and doing string math against the module root (`importPathOf`, `inModuleDir`).

## Cross-package inbound events

An `InboundEvent.Source` is a typed reference to another api package's `OutboundEvent` var. To generate the hook
wiring and the handler signature, genservice must read that source package's In/Out structs. `resolveSource` maps
the source import path to its on-disk directory (string math against the module root, no `go list`) and parses it
into another `service` model. This only works for sources inside the same module, which holds for every
intra-project event.

## -check and golden tests

`-check` regenerates in memory and compares against the files on disk: it writes nothing and exits 2 if any output
is stale (a CI guard), 1 on error, 0 when current. It shares the exact `emitAll` collection path with normal
generation, so what `-check` validates is what a write would produce. A write leaves a file that is current alone, so
the files it reports are the ones that changed.

`genservice_test.go` runs the generators against the `testdata` fixtures in place and asserts byte equality
against the committed output (`TestGoldens`, refreshable with `-update`); `TestManifestModifiedAtStable` pins the
timestamp-stability property. The goldens are compared in place rather than in a temp copy, because service-
directory generation needs `go.mod` resolution, which fails for a directory copied outside the module
tree. The committed fixture files therefore *are* the goldens.

`TestMicroservicesAreCurrent` does the same for every microservice of the repository, which it finds by walking the
tree: after a change to the generator or its templates, regenerate all of them, not only the fixtures.

Byte equality proves that output is stable, not that it compiles, and `./...` skips `testdata`. `TestFixturesCompile`
therefore runs `go vet` on every package of the golden fixtures, which type-checks the generated files together with
the hand-written ones and the tests. It runs the go command, so `-short` skips it. After a change to what a fixture
generates, also run its own tests (`go test ./cmd/genservice/testdata/aliased/`): only a run catches a microservice
that compiles but fails at startup, as one did when a duration config was classified as a struct config.

## Fixtures

- `testdata/svc` is a full microservice exercising every feature kind: functions (with magic HTTP args, a route on another
  host, and the `xxxOut` task suffix), a web handler, tasks, a workflow, a cross-package inbound event (sourced from
  `testdata/src`), an outbound event (`OnPeerSeen`), counter/gauge(observable)/histogram metrics,
  secret/callback/duration configs, a ticker, plus a domain type (`Pet`), an alias of another api package's type
  (`SrcThing`) and an external type (`time.Time`) to exercise qualification across the service-package files. Two fields
  pin the import-direction rules for events, each typed from a package no other feature imports: the inbound source
  event carries a `net/url` field, and so `net/url` must appear in `intermediate.go` (the handler signature) but the
  golden regresses if an inbound event's source-package field types stop reaching `intermediate.go`; the outbound event
  carries a `net/netip` field, and so `net/netip` must appear in `client.go` (the `Trigger`) but *not* in
  `intermediate.go`, the golden regressing if an outbound event's field types start leaking into the handler file that
  has no handler for it. `Greet` and `Upload` require claims, `Ping` and `Status` are manual, `Browse` has a method in
  lowercase, an array and a generic type, `Zone` and `Grace` are configs whose types are aliases, and `notzero` tags on
  `Pet.Name`, `ProcessStepIn.Item` and the source event's `Detail` make a zero input fail validation.
- `testdata/src` is a minimal microservice that fires the outbound event `svc` sinks.
- `testdata/configonly` is an endpoint-less service (only configs and one metric). Beyond pinning the no-Subscribe
  import mix, its `time.Duration`-valued metric is the *sole* `time` user, so the golden regresses if a metric
  value type's package stops being resolved into `intermediate.go`'s imports. `svc` cannot pin this because its
  duration config imports `time` regardless.
- `testdata/aliased` and its inbound-event source `testdata/aliasedsrc` name packages under aliases and by their
  paths: a redundant `time "time"`, a redundant alias of a versioned path (`jwt`), the alias that a package declaring
  another name needs (`trace` for `.../trace/v1`), a versioned path left bare (`yaml`), and an aliased source package
  whose own fields use an alias (`u "net/url"`). It also has a `url.URL` config, a struct config of a package imported
  as `value`, which a parameter of the generated validator would hide if it were named `value`, a duration metric, a
  fractional time budget, and a workflow whose input type no other feature uses. Its generated files import each
  package under the name its types use, and none imports a package it does not use.

## Syncing handler godoc

`definition.go` is the single source of a feature's description, but that description is a human's first stop when
reading the handler in `service.go`, not the api package. So `emitServiceDocs` keeps the two in lockstep: after the
five artifacts are built, it rewrites the godoc of every `*Service` method named after a feature to match that
feature's description, as a `/* */` block comment. This is the one place genservice edits hand-written code, so it
is deliberately narrow.

- **Which methods.** The kinds whose handler is a `*Service` method named exactly after the feature -
  functions, web handlers, tasks, workflows, inbound events, and tickers (`serviceDocKinds`) - take the feature's
  description verbatim. An observable metric's `OnObserveXxx` and a callback config's `OnChangedXxx` are also
  hand-written on `*Service`, but their names carry a fixed prefix, so a verbatim description would not open with
  the method name (the godoc convention, which some downstream linters enforce). For those, `handlerDocs`
  synthesizes a fixed first line naming the method (`OnObserveXxx emits the observed value of the Xxx metric.`,
  `OnChangedXxx is called when the Xxx config property changes.`) and appends the feature's description as a second
  paragraph. The generated surface (recorders, getters) that backs those callbacks lives on the intermediate and is
  untouched. A method whose name matches no feature (a private helper, `OnStartup`, an `OnObserve`/`OnChanged` for a
  non-observable/non-callback feature) is left alone, as is a same-named method on a different receiver.
- **Byte splice, not reprint.** The edit is a positional splice against the original file text (locate the existing
  `Doc` comment group by AST offset and replace it, or insert before the `func` keyword when there is none), not a
  `go/printer` round-trip. Reprinting the whole file would reformat unrelated hand-written code and reorder or drop
  comments; splicing touches only the located doc regions. The result is re-parsed to guarantee valid Go before it
  is written.
- **`/* */` style.** Descriptions are multi-line prose lifted verbatim from `definition.go`; a block comment
  carries them without a per-line `//` prefix that gofmt-alignment and hand-editing would fight over. A pre-existing
  `//` doc is replaced by the block form, so re-running is idempotent (`TestGoldens` and `-check` stay stable).
  Directives, such as `//go:noinline` and `//nolint:gocyclo`, are part of the comment group that is replaced, so they
  are written back below the block, where they take effect and Go leaves them out of the godoc.
- **Only changed files are emitted.** `emitServiceDocs` returns an `output` only for a file whose bytes actually
  change, so an already-synced directory produces nothing and `-check` does not flag it. Generated files and
  `_test.go` files are skipped. A file is generated if Go's standard marker is a comment line of its own above the
  package clause (`isGenerated`). Do not search the file's text for the marker instead: a `service.go` that holds it in
  a string would be skipped, and its handlers stubbed again on every run.

## Scaffolding handlers

Every feature that has a `*Service` method (functions, web handlers, tasks, workflows, inbound events, tickers, and
the `OnObserve`/`OnChanged` callbacks of observable metrics and callback configs - an outbound event has none)
starts as a compiling stub, so the agent fills in a body rather than authoring a signature by hand. `emitServiceCode`
combines this with the godoc sync, because both edit `service.go` and two separate outputs for one file would
clobber each other: it runs `emitServiceDocs`, then appends stubs on top of the already-synced bytes, and returns a
single `service.go` output.

- **Signature and godoc are projected from definition.go, so they cannot drift.** `buildHandlerStub` reuses the same
  field qualification as the mock (`standardMock`, so a domain type is written `svcapi.T` in the service package),
  and the godoc is `handlerDocs`' entry for that handler - the identical value the sync path would enforce. Web and
  workflow signatures are fixed shapes (`w, r` / the graph builder). Imports the signature needs (`context`,
  `net/http`, the `workflow` package for a task's `flow` or a workflow's graph, the packages of the field types, and
  the api or source package for a domain field) are merged into `service.go`'s import block by the shared
  `appendGoDecls`. It adds an import unless one of the file's imports already binds the same name to the same path:
  an import with that alias, or an unaliased one, which binds the name its path suggests, or the same name as an
  unaliased import the stub needs. So an api alias `jwt "github.com/golang-jwt/jwt/v5"` beside a bare import of it in
  `service.go` reuses the bare import, and a stub that needs `payload "example.net/foreign"` beside a bare import of
  that path gets its alias. A wrong guess leaves the hand-written file failing `go vet`, where the agent may fix it.
- **The body is a TODO plus a naked return; a workflow gets a `NewGraph` starter** that returns an empty graph,
  which fails `graph.Validate()` at run time until the agent defines it - a loud "not implemented" for the one kind
  where a silent zero return would look valid.
- **Only an outbound event on `:435` stands for a call to remote clients** (`isRemote`), and it has no handler. A
  function or a web handler on `:435` is an endpoint of the microservice's own, so it gets the stub and the test of any
  other.
- **Append-only, keyed by method existence.** `existingServiceMethods` scans every hand-written `.go` file for
  `*Service` methods; a feature whose handler is defined anywhere is skipped, so a fully implemented microservice
  regenerates to no change and `-check` stays stable. A feature's handler is stubbed exactly once, then owned by the
  agent.

## Scaffolding feature tests

Every feature kind has a recommended integration-test shape (the `add-*` skills describe it). `emitServiceTests`
generates that placeholder into `service_test.go` so a feature always starts with a compiling test stub, rather than
depending on a human to paste the pattern. This is the second in-place edit of hand-written code, and like the
godoc sync it is deliberately narrow: it only ever *appends* what is missing.

- **Append-only, keyed by function name.** A feature is considered covered once a function of its test's name
  (`Test<Name>_<Suffix>`) exists in any of the microservice's `_test.go` files (`existingTestFuncs`), the exact
  parallel of `existingServiceMethods` on the handler side - both delegate to one `scanFuncDecls` that walks every
  hand-written file, so a handler or test split across several files is still found and never duplicated.
  `emitServiceTests` renders a scaffold only for features whose test function is absent (appending it to
  `service_test.go`), so a hand-filled test is never rewritten and a re-run is a no-op. It
  returns an `output` only when it added something, so `-check` does not flag an already-covered directory. The
  scaffold still carries a `// MARKER: <Feature>` comment, but for feature-code navigation (`grep "MARKER: X"`), not
  for coverage detection. The trade-off versus keying on the marker: renaming a generated test away from the
  convention yields one redundant empty scaffold on the next run (a different name, so never a duplicate-symbol
  error), which the handler side cannot suffer because a method name is fixed by the `ToDo` interface.
- **Which kinds.** Functions, web handlers, tasks, workflows, inbound and outbound events, and tickers always get a
  scaffold; a config only when it is a `Callback` and a metric only when it is `Observable` - matching the kinds
  that have a `*Service` method to exercise. The test function name is `Test<Name>_<Suffix>` using the decorative
  `Name` const (so it reads as a human following the skill would author), with the `OnChanged`/`OnObserve` prefix
  for callback configs and observable metrics; the marker is always the bare feature name.
- **The scaffold compiles; the assertions are commented.** Each scaffold emits the setup a human would write (the
  tester/client/executor for that kind, `app.Add`, `RunInTest`) and a `/* */` HINT block holding the `t.Run` pattern as
  pseudo-code, whose shape per kind is in `service_test.txt` too. gofmt does not reindent the inside of a block comment,
  so the template writes the tabs of the pattern as they are to appear. Only the setup is live Go, so the stub compiles
  and passes immediately; the template therefore adds `_ = client` / `_ = exec` style blank references for identifiers
  used only inside the HINT (a few skill scaffolds omit these and would not compile as-is - the generated form always
  includes them). Imports are computed from the compiling part only (e.g. a workflow scaffold pulls in
  `foreman`/`foremanapi`, everything else stays in the comment).
- **The test of an outbound event on `:435` does not call it.** Its setup adds a mock of the HTTP ingress, whose
  `RelayToSocket` gets the event as the ingress does. The HINT has it check the selector with
  `httpingressapi.SelectorOf` and answer as a remote client, and the agent call the function that fires the event, since
  that is what the microservice does with it. A mock with no handler answers with an empty response whatever the
  selector, so the check of the labels is only as good as the HINT that the agent fills in. The scaffold has a tester
  and no client, since a microservice with events alone has no `Client` to call.
- **Create vs. append.** When `service_test.go` is absent, `createGoFile` writes a fresh file (package clause, the
  computed imports, the scaffolds) and gofmts it. When it exists, `appendGoDecls` appends the new functions and
  adds only the imports the file lacks, inserting them into the existing import block; the final `format.Source`
  sorts them into place without disturbing the file's other imports or hand-written code (gofmt operates on source
  text, so comments survive). The `svc`/`configonly` goldens pin the create path; `servicetest_test.go` pins the
  marker detection, kind selection, and the append/import-merge path.

## What genservice does not touch

- `*api/clientext.go` - hand-written client extensions that cannot be derived from `definition.go`. Never read or
  written.
- `service.go` handler *bodies* and `OnStartup`/`OnShutdown` - the hand-written half of the microservice. genservice
  syncs a handler's godoc and appends a stub for a missing handler, but never touches an existing handler's body
  (see Syncing handler godoc and Scaffolding handlers).
- `service_test.go` test *bodies* - once a feature has a test function of its name (`Test<Name>_<Suffix>`), it is
  never rewritten; genservice only appends stubs for features that lack one (see Scaffolding feature tests).
- Anything outside the api package and the service directory.

## Known limitations

- genservice takes a package's name from its path. A package whose name differs must be imported under an alias in
  the api package, and two such packages that each declare the other's path element compile against the wrong types
  in generated code without an error (Package names in copied code).
- Dot imports are not supported: genservice does not resolve dot-imported names in the types it copies, and it
  leaves dot imports in hand-written files as they are, so a collision with a name they bring in surfaces at
  `go vet`.
- Metric labels are assumed to be string-typed, which holds for every current metric.
- A `Value` conversion to a qualified name is not checked: telling `time.Duration(0)` from a call to a function of
  another package, such as `strconv.Itoa(0)`, takes type-checking, so the latter passes and the generated code fails
  to compile.
