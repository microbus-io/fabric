# define

The typed vocabulary a microservice's api package `definition.go` uses to declare every feature it exposes.
`cmd/genservice` reads these `define.*` literals statically (via AST) and generates `intermediate.go`,
`client.go`, `mock.go`, and `manifest.yaml` from them. `definition.go` is the single source of truth; the
generated files never drift because they are projections of it.

## Design Rationale

### Literals only

The generator resolves field values statically, without running the code, so a `definition.go` may use only
constant literals, struct literals as In/Out/Value type carriers, and references to other `define.*` vars
(including cross-package). No concatenation, function calls, or conditionals. The generator errors on a
non-resolvable field. If expressions ever become genuinely necessary, that is a deliberate future change, not
something to slip in.

### In, Out, and Value are type carriers, not runtime values

`In`/`Out`/`Value` exist solely so the generator can read a Go type out of the source; they are never used at
runtime. `In: FooIn{}` carries the type `FooIn` via a composite literal; `Value: int(0)` carries `int` via a
conversion, which keeps the type readable from pure AST (a `CallExpr` whose `Fun` is the type identifier). A bare
literal carries the type Go gives it (`0` an `int`, `0.0` a `float64`), which its syntax shows, but the skills write
the conversion so that the type is explicit.

This is also why the types are not generic. Generic type parameters would add type machinery for zero runtime
benefit (the params would be phantom), force an explicit `[IN, OUT]` on every literal (Go has no
composite-literal inference), and break the clean `InboundEvent{Source: ...}` cross-package reference. Value
carriers keep every feature a flat, labeled struct literal.

### Routing fields are flattened, not embedded

`Host`, `Method` and `Route` are repeated across the five routable feature kinds, and `RequiredClaims`, `TimeBudget`,
`LoadBalancing`, `Manual` and `Tags` across the four that subscribe to their own route (an outbound event has none of
them), rather than shared via an embedded base. Go composite literals cannot set *promoted* fields of an embedded type,
and an unexported base cannot be named cross-package, so embedding would force `define.Function{Endpoint:
define.Endpoint{...}}` at every call site. Flattening keeps the repetition here, once, so each `definition.go` reads as
a flat literal. `URL()` is therefore a one-line method on each of the five routable kinds.

### Host and URL()

Every routable literal sets `Host: Hostname` (the api package's own `Hostname` const). `URL()` joins `Host`
and `Route` and is what callers use to name an endpoint in graph and task references (e.g.
`creditflowapi.CreditApproval.URL()`). The per-literal `Host: Hostname` repetition is the cost of keeping `URL()`
on the shared types without a runtime hostname registry; the skills' templates write it.

`joinHostAndPath` is a verbatim copy of `httpx.JoinHostAndPath` so that `define` depends only on the standard
library, never on a framework package. `define_test.go` pins the copy to `httpx.JoinHostAndPath` to catch
drift.

`MethodURL()` adds the method, which tells apart the endpoints of a REST API that share a URL. It returns what the
definition declares, so `ANY` stays `ANY`: which one method to use in its place is for the code that uses the endpoint.

### InboundEvent references the source's OutboundEvent

`InboundEvent.Source` is typed `OutboundEvent` (not `any`), so a removed or renamed event in the source
microservice is a compile error in every consumer. The Service method that handles the event is named after
the `InboundEvent` var, consistent with how every other feature's handler name derives from its var name; there
is no separate `Handler` field.

The var must be named after the source event, and genservice rejects one that is not. The subscription is
registered by the source microservice's generated hook, which names it after the event, so the parity is what lets
the var's `Name` name the subscription, as every other declaration's does: `svc.ActivateSubscription(x.Name)` finds
a manual inbound event. A consequence is that the name of a sink's var must be free in its api package. A sink of
same-named events of two sources would need two vars of one name, which Go refuses, and so would a microservice that
sinks `OnUpdated` and fires an `OnUpdated` of its own. The workaround is a second microservice that sinks the event
and fires it again under another name. Sources are asked to name events after their subject (`OnUserUpdated`, not
`OnUpdated`), which makes such clashes rare.

No feature may be named `OnStartup` or `OnShutdown`, which name the lifecycle callbacks in the generated `ToDo`
interface and `Mock`. For most kinds the handler would collide with the callback. An outbound event has no handler
in its own microservice, but its sinks would be named after it, so genservice rejects the name at the source, and
tells a sink of such an event to have the source rename it.

The alternative, letting the sink name its var freely and pass that name to the hook, needs the hook to take a
name per registration. A `WithName` on the `Hook`, like `ForHost` and `WithOptions`, applies to every registration
made through that hook value, which suits a host or options but not a name that must be unique, and a name
argument on each hook method breaks every hook written by hand. Parity costs nothing until a clash is real, and
relaxing the check later breaks nothing.

`InboundEvent` also carries `RequiredClaims`, `TimeBudget`, `LoadBalancing`, `Manual` and `Tags`, the options of
the sink's subscription. It has no `Host`/`Method`/`Route` of its own (those come from `Source`), so it is not a
routable kind with a `URL()`. genservice renders the options into the generated hook wiring as
`NewHook(svc).WithOptions(...).OnX(svc.OnX)`, omitting `WithOptions` entirely when none are set. `OutboundEvent` has
none of them: each sink's subscription is its own, the claims are checked by the receiver, and the event takes the
deadline of the context that fires it. `LoadBalancing: define.None` is the load-bearing one: it makes
every replica process the event (the cache-invalidation pattern), versus the default queue where one replica
handles each delivery.

### Name repeats the var's name

Every declaration sets `Name` to the name of its var (`var Foo = define.Function{Name: "Foo", ...}`). The var's name
is a feature's identity: it names the handler, the `MARKER`, the subscription, the ticker and the config. Code also
has to name the feature at run time, as in `svc.ActivateSubscription(fooapi.Foo.Name)` for a manual subscription, and
Go cannot give a var's name at run time, so without the field that code repeats the name as a string that only
happens to match. Generated code never writes a feature's name as a string either: it registers, reads and sets
each subscription, ticker and config through the field, so that the name code uses is the one registered by
construction.

The field states the name twice, which is what this package otherwise avoids (there is no `Handler` field, above).
genservice therefore rejects a declaration whose `Name` is missing, is not a string literal, or differs from its var,
so the two cannot become two sources of truth. It checks the field and does not write it: genservice derives files
from `definition.go` and never edits it, so the agent writes `Name` when it creates the declaration, as the skills'
templates do, and renames it with the var.

An inbound event's subscription is named by the source microservice's generated hook, after the source event. The
sink's var is named after the source event too (above), so its `Name` names the subscription.

### Descriptions live in godoc, not a field

There is no `Description` field on any type. The endpoint/feature description is the godoc on the var, which
keeps each literal purely structural and makes `go doc` of the api package a readable contract. Per-field
descriptions live in `jsonschema_description:"..."` tags on the In/Out struct fields.

### Config: explicit Value, verbatim Validation, string Default

`Config.Value` is an explicit type carrier rather than a type derived from `Validation`. The deciding factor is
that a config value may be an arbitrary JSON-unmarshalable struct, which the cfg validation grammar cannot name
(`json` only means "valid JSON", not "a `MyStruct`").

`Validation` stays the verbatim cfg expression on the raw string. It is kept whole rather than split into a
constraint-only form because cfg's string validators (`str`, `url`, `email`, `json`, `set`) are validator
selectors, not "str + constraint", so they do not decompose cleanly. The generator checks it against `Value` only
for a struct config, whose rule can only be `json` or `optional json`, or empty.

`Default` stays a raw string because the source of truth for a config value is always a string (from YAML or
env); the default flows through the same validate-then-convert path as a supplied value. A `Default any` would
have to be normalized back to a string anyway.

A struct-valued config (`Value: MyStruct{}`, `Validation: "json"`) is fully runtime-supported: the configurator
canonicalizes a nested YAML value to a JSON string, the generated getter json-unmarshals it, and the generated
`cfg.Validator` closure rejects a value that does not unmarshal into the carrier type or that fails
`dv8.Validate` (struct tags plus a custom `Validate` method).

### Metric carries Value and Labels

The recorder method's value type (`int` vs `float64`, which varies independently of kind) and its label
parameters live only in the hand-written recorder method in today's code. To generate that method they must be
declared, hence `Value` (the numeric type carrier) and `Labels` (the recorder's additional parameter names).
Labels are assumed string-typed, which holds for every current microservice; revisit only if a non-string label
appears. A label is a parameter name, so it is a Go identifier, such as `http_method` rather than `http.method`.
