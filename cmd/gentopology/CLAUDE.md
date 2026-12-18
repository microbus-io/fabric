# cmd/gentopology

Renders the application's topology diagram (a Mermaid graph) by walking
the bundle's source code. For each microservice, detects what other microservices it
depends on, what events it hooks, whether it touches SQL, and whether
it makes HTTP egress calls + which external host(s).

## Why this tool exists

The topology of a Microbus app - what depends on what, what touches a
database, what calls out - is operator-facing documentation.

`gentopology` derives it from the code. The manifest does not carry it:
the manifest is a microservice's interface contract, what it exposes,
while its dependencies, database and cloud hosts shift with every
internal refactor and would only duplicate what the code says.

## Pipeline position

```
source code  --(scan: deps + events + sql + cloud)-->  topology.mmd
```

`manifest.yaml` is read for the name and hostname of a microservice, and
for the ports of its routes (Trust-root highlighting). Everything else is
derived from the code.

## Detection signals

Per microservice, over the non-test code of its directory and
subdirectories (`pkgresolver.GoFiles`, which gencreds uses too):

- **Service deps** - every `*api` import of another microservice that has
  at least one `<alias>.NewClient(...)`, `<alias>.NewMulticastClient(...)`,
  `<alias>.NewMulticastTrigger(...)` or `<alias>.NewSubgraph(...)` call
  site. A subgraph runs on the foreman, but what the task depends on is
  the microservice whose workflow it runs. Aliases are resolved per file,
  by the code that gencreds uses (`pkgresolver.APIImports`). The dep
  target is resolved by reading the imported package's `definition.go`
  Hostname constant.
- **Event subscriptions** - every `<alias>.NewHook(...)` call site. Same
  alias and hostname resolution as deps.
- **SQL** - presence of `import "database/sql"` or
  `import "github.com/microbus-io/sequel"` (or anything under `sequel/`),
  or of the dwarf engine, which needs a database.
- **Python** - presence of `import "github.com/microbus-io/pyvenv"` (or
  anything under `pyvenv/`).
- **HTTP egress + external host** - presence of `httpegressapi` import
  triggers a URL-literal scan: every `https?://<host>` in non-test
  source code, and in the `Default` of the configs declared in the
  microservice's own `definition.go`, is collected, hostnames matching
  bundle microservices are filtered out, and the result determines the
  cloud value. The rest of the `*api` package is not scanned: the URLs in
  its generated client and field descriptions are not called.
  - exactly one external host → that hostname
  - zero or multiple → `"various"`

  The URL scan reads raw bytes (not the AST) to catch literals in
  composite-literal initializers, string concat, etc. Comments are blanked
  first, so the URL of a license header is not taken for a cloud host. A
  false positive, such as a URL in an error message, widens the cloud to
  `"various"`, which is the safe default.

## Filter: only microservices in the bundle

The graph excludes microservices that aren't in the bundle, even if their
*api packages are imported. A bundled microservice that imports a non-
bundled `*api` is a wire-dead dependency at runtime; surfacing it
would mislead the operator.

The bundle is resolved from `--bundle main.go`'s `app.Add(...)` calls,
by the code that gencreds uses (`cmd/internal/bundle`). Arguments whose leading selector
chain doesn't root in a known import alias (variadic spreads, range-loop
adds, factory expressions, var-bound microservices) are reported on stderr
with the offending file:line, then skipped. The diagram excludes them;
the operator notices the warning and decides whether to refactor the
add-call into a recognizable shape.

## Edge selection

A *api import that has BOTH client calls and hook calls produces both
a solid `--->` edge and a dotted `-..->` edge. A *api import that has
ONLY hook calls produces only the dotted edge - drawing a dep arrow on
top would be redundant since the event flow already conveys the
dependency.

## Output format

The mermaid follows the convention the framework was already using:

```
graph LR
    classDef core fill:#ed2e92,...
    classDef svc fill:#32a7c1,...
    classDef danger fill:#f15922,...
    classDef ext fill:#e5f4f3,...

    foo.example[Foo<br>foo.example] ---> bar.example[Bar<br>bar.example]
    foo.example --->|danger| trustroot.core[TrustRoot<br>trustroot.core]
    foo.example --- foo.example.db[(SQL)]
    bar.example --- bar.example.cloud@{shape: cloud, label: "api.example.com"}
    src.example -..-> sink.example

    class foo.example,bar.example,... svc
    class some.core,... core
    class trustroot.core,... danger
    class foo.example.db,bar.example.cloud,... ext
```

Services are ordered by reverse-hostname (`hello.example` →
`example.hello`) so domain-suffix groups appear adjacent. The first
appearance of each microservice emits the full label; subsequent edge
mentions use the bare hostname.

## Trust-root highlighting

A microservice that exposes any endpoint on port `:666` (the trust-root port, such as token minting) is rendered with
`classDef danger` (orange `#f15922`) instead of `svc`/`core`, and every dep edge pointing at it carries a `|danger|`
label. Event edges into a danger microservice are also labeled.

Detection is manifest-driven: `serviceFromDir` reads `webs`, `functions`, `tasks`, and `workflows` and flags the
microservice if any route's port is `:666`, on its own hostname or on another (`//host:666/path`). Outbound and inbound
events are excluded, since those are conventionally on `:417`, and the trust-root capability is about caller-reachable
RPC/web/task/workflow endpoints, not event subscriptions.

The danger class overrides the `.core` suffix rule, so trust-root core microservices (e.g. `access.token.core`,
`bearer.token.core`) appear orange rather than pink. This is intentional: a reader scanning the diagram for
elevated-privilege microservices should see them at a glance.

## `--check` mode

`--check` exits non-zero (code 2, `errCheckDiff` sentinel) if the
existing `topology.mmd` would change under regen. CI can invoke
gentopology with `--check` to flag unrendered drift.

## Things that would surprise future-me

- **The display name falls back to the lowercase directory base name**
  when `manifest.yaml` lacks `general.name`, which loses the case of a name
  such as "HTTPIngress". genservice writes it from the `Name` const of
  `definition.go`, so regenerating the microservice fixes it.
- **The bundle filter changes meaning over time.** A microservice removed
  from `main/main.go` disappears from the topology even if other
  bundled microservices still import its *api package. That's intentional -
  the topology shows runtime relationships, not compile-time ones.
- **`go list` requires CWD = main.go's directory** for `--bundle` mode.
  The tool sets it via `cmd.Dir = workDir` so callers don't have to.
- **`go list` failures abort with a real error.** With the `-e` flag set,
  `go list` itself succeeds for missing packages (returned `Dir` is
  empty), so an error from `goListDirs` represents a genuine toolchain
  failure (broken module, missing `go`, malformed `go.mod`) rather than
  a missing dependency. Do not skip on it: that would leave edges out of the
  diagram and hide a broken environment.
- **Hook-only deps produce only the dotted edge.** If a future use
  case wants both edges, the renderer needs a flag - today the dotted
  edge is treated as superseding the solid one.
