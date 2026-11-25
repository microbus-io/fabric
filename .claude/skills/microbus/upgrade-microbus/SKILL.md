---
name: upgrade-microbus
description: TRIGGER when the user asks to upgrade the project to a newer or the latest version of Microbus, or to update the framework. Each Microbus release ships this one self-contained skill; it applies that release's single-version migration, then chains to the next release's copy of this skill until the target version is reached.
---

**CRITICAL**: Do NOT explore or analyze the project unless a migration step below tells you to. This skill is self-contained.

**CRITICAL**: This skill is self-propagating. It migrates the project by exactly one version increment (Phase 1), then replaces itself on disk with the next release's copy of this same skill and runs that (Phase 2). Only the "Release constants" and Step 3 differ between releases; the Phase 1 and Phase 2 machinery is identical in every release.

## Release Constants

*The only part of this skill a release author edits. Set these when cutting a release.*

- **`SOURCE`** = the version this release upgrades **from** (the previous release), e.g. `v1.44.0`.
- **`DEST`** = this release's own version, e.g. `v1.45.0`.
- **Migration** = the source edits taking a project from `SOURCE` to `DEST`, authored in Step 3. Empty when the release has no breaking changes.

```
SOURCE = v1.51.0
DEST   = v1.52.0
```

<!-- RELEASE AUTHOR: set SOURCE and DEST above, and fill Step 3, when cutting a release. -->

## Workflow

Copy this checklist and track your progress:

```
Upgrade Microbus:
- [ ] Step 1: Read the CURRENT and TARGET versions
- [ ] Step 2: Phase 1 - apply this release's increment (SOURCE -> DEST)
- [ ] Step 3: (release-specific migration, invoked by Step 2)
- [ ] Step 4: Phase 2 - chain to the next release, or finish
```

### Step 1: Read the CURRENT and TARGET Versions

Read the `github.com/microbus-io/fabric` version from `go.mod`; call it **`CURRENT`**. If the dependency is absent, this is not a Microbus project; exit.

Determine the **`TARGET`**. In order of precedence: the `TARGET` carried forward from the previous hop of the chain (see Step 4); the version the user named when starting the upgrade; or, if the user asked only to update or go to "latest", the latest published version:

```shell
go list -m -versions github.com/microbus-io/fabric
```

The versions are listed oldest to newest. A user-supplied `TARGET` is fixed for the whole run: carry it across every hop and do not silently re-derive it as "latest" on a later hop. If `CURRENT` is already `TARGET` (or newer), there is nothing to do; exit.

### Step 2: Phase 1 - Apply This Release's Increment (SOURCE -> DEST)

If `CURRENT` is not equal to `SOURCE`, skip straight to Step 4. (This happens on the very first hop: the project's installed copy of the skill is `CURRENT`'s own release, so its `DEST` equals `CURRENT` and its `SOURCE` is one behind - Phase 1 has nothing to do, and its only job is to bootstrap the chain in Step 4.)

Otherwise the project is exactly one version behind this release. Migrate it:

1. Pin the framework to `DEST`:

   ```shell
   go get github.com/microbus-io/fabric@DEST
   ```

2. Apply the migration in Step 3.

3. Regenerate each microservice's boilerplate with this release's generator, resolve dependencies, and compile-gate:

   ```shell
   find . -path ./vendor -prune -o -name definition.go -path '*api/definition.go' -print \
     | while read -r def; do
         svcdir=$(dirname "$(dirname "$def")")
         go run github.com/microbus-io/fabric/cmd/genservice "$svcdir"
       done
   go mod tidy
   go vet ./...
   ```

   `go vet` must pass before Step 4. A grep-guided or manual migration can leave a compile error at a site it could not fix mechanically; resolve those now - with the user when the fix is a design choice - so the project compiles at `DEST`. (A migration may deliberately leave a runtime `// TODO:` that still compiles; the final `go test` in Step 4 surfaces it.)

### Step 3: Release-Specific Migration (v1.51.0 -> v1.52.0)

*Invoked by Step 2. This is `DEST`'s migration; a release author replaces it when cutting the next release (see "Authoring framework upgrade skills" in the repo-root `CLAUDE.md`). Confine it to source edits - Step 2 owns the per-increment `genservice` + `go vet`, and Step 4 owns the final `go test`.*

v1.52.0 is mostly stability fixes, which need no edit. It moves three framework packages under `internal/`, where a
project can no longer import them: `github.com/microbus-io/fabric/transport`, `github.com/microbus-io/fabric/utils`
and `github.com/microbus-io/fabric/mem`. The generated `mock.go` of a microservice with a workflow imported `utils`,
and Step 2's `genservice` rewrites it, so only hand-written code needs an edit (3a). The foreman now ignores the
`Baggage` of the flow options passed to `Create` and `Run` (3b). A few other changes can alter what a project sees at
runtime (3c). The token services' `JWKS` endpoint gains an output (3d). LLM and MCP tool names change, and `Chat`
rejects tool URLs with query arguments (3e). `genservice` rejects a `definition.go` field set from a named constant
(3f).

#### 3a. Replace the Imports of the Moved Packages (Grep-Guided)

Find the code that imports them:

```bash
grep -rlE --include='*.go' --exclude-dir=vendor '"github.com/microbus-io/fabric/(transport|utils|mem)"' . \
  | xargs -r grep -L 'Code generated .* DO NOT EDIT'
```

Rewrite each use with the standard library, or with a copy of the function in the project:

- `utils.RandomIdentifier(n)`: `rand.Text()` from `crypto/rand` for an unguessable string of 26 characters, or a
  hex-formatted `rand.Uint64()` from `math/rand/v2` for a short unique suffix. Where the code needs exactly `n`
  alphanumeric characters, copy the function.
- `utils.SyncMap[K, V]`: a map guarded by a `sync.RWMutex`, or `sync.Map` where its untyped API is acceptable.
- `utils.UnsafeBytesToString(b)` and `utils.UnsafeStringToBytes(s)`: `string(b)` and `[]byte(s)`, which copy.
- `mem.Alloc(n)`, `mem.Free(b)` and `mem.Copy(b)`: `make([]byte, n)`, nothing, and `bytes.Clone(b)`.
- `utils.ToKebabCase`, `utils.ToSnakeCase`, `utils.IsUpperCaseIdentifier`, `utils.IsLowerCaseIdentifier`,
  `utils.LooksLikeJWT`, `utils.AnyToString`, `utils.IsNil` and `utils.Testing`: copy the function from this release's
  module cache, where it lives at `$(go env GOMODCACHE)/github.com/microbus-io/fabric@v1.52.0/internal/utils`.
- Anything in `transport`: it was the connector's own plumbing, with no replacement. Ask the user what the code
  needs it for.

A new import can land out of order, so run `gofmt -w` on each file edited.

#### 3b. Stop Setting `Baggage` in the Foreman's Flow Options (Grep-Guided)

The foreman sets a flow's `Baggage` from the verified actor claims of whoever calls `Create` or `Run`, leaves it empty
for a caller with no actor, and ignores any `Baggage` in the `workflow.FlowOptions` passed to it. The flow's tasks run
as that actor. Find code that sets it:

```bash
grep -rlE --include='*.go' --exclude-dir=vendor '\bBaggage\s*:|\.Baggage\s*=[^=]' . \
  | xargs -r grep -L 'Code generated .* DO NOT EDIT' | xargs -r grep -nE '\bBaggage\s*:|\.Baggage\s*=[^=]'
```

A match that is not a `workflow.FlowOptions` is unrelated: leave it. At each other site:

- **In a test**, where the baggage stood in for the caller's actor, drop it and make the call as that actor instead,
  e.g. `foremanapi.NewClient(tester).WithOptions(pub.Actor(claims)).Create(ctx, ...)`.
- **In production code**, a flow started from inside a request already runs as that request's actor, so drop the
  baggage. Code that used the baggage to run a flow as a different identity than its caller no longer can: tell the
  user, and ask how that flow should get its identity.

#### 3c. Tell the User About the Runtime Changes

These need no edit, but can change what a project sees at runtime:

- **LOCAL inference.** Without `MICROBUS_DEPLOYMENT`, a `MICROBUS_NATS` list selects LOCAL only when every broker in
  it is on the local machine. A list that mixes a local and a remote broker now selects PROD, which enforces the
  ingress port firewall and the egress destination guard.
- **The egress guard** in PROD and LAB also refuses `100.64.0.0/10` (carrier-grade NAT, and Tailscale addresses),
  reserved ranges, and IPv6 addresses that embed a refused IPv4 address. With `HTTP_PROXY` or `HTTPS_PROXY` set, a
  request through the proxy is checked by the host in its URL and the proxy must enforce the rest, and the egress
  fails to start if the setting cannot be parsed.
- **TESTING tokens.** A test that calls with `pub.Actor` claims whose `exp` is in the past, or whose `exp` or `nbf` is
  not a number, now gets a 401.
- **Error statuses.** An error that wraps a `TracedError`, for example through `fmt.Errorf("...: %w", err)`, now
  returns the wrapped error's status code rather than a 500. A test that expected the 500 may fail.
- **The ingress `Ports` config** rejects a malformed value as invalid, where the ingress used to drop its listeners.
- **Token keys expire.** Verifiers trust each key a token service publishes for its `JWKSMaxAge` config (15m by
  default), refreshing it before then, so a bearer key removed from `PrivateKey` or `AltPrivateKey` stops verifying
  within that time of every replica applying the change.

#### 3d. Adapt Calls to the Token Services' `JWKS` (Grep-Guided)

The `JWKS` endpoint of `access.token.core` and `bearer.token.core` gains a `maxAgeSeconds` output: the generated
`JWKS` client method returns `(keys, maxAgeSeconds, err)`, a multicast client's `JWKS` yields responses whose `Get()`
returns the same three values, and a `MockJWKS` handler returns them too. Find hand-written callers:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor '\.JWKS\(|MockJWKS\(' . | grep -v '/mock.go:\|/mock_test.go:\|/client.go:'
```

A match on a `JWKS` of anything other than the two token services is unrelated: leave it. Add the output at each call (`keys, _, err := ...JWKS(ctx)` where the max age is not needed, or `keys, _, err :=
r.Get()` on each response of a multicast call), and return a max age
from each `MockJWKS` handler, such as `int((15 * time.Minute).Seconds())`.

#### 3e. Take Tool Names From the Tools a Mock LLM Receives (Grep-Guided)

`llm.core` and the MCP portal name each tool after its endpoint name and a hash of its method and URL: the
`Arithmetic` endpoint of `calculator.example` is now the tool `Arithmetic_` followed by 12 hex digits, where it was
`Arithmetic`, or `Arithmetic_2` when another endpoint shared the name. A test that mocks a
provider's `Turn` and returns a tool call by the old name now gets `tool not found`. Find them:

```bash
grep -rnE --include='*_test.go' --exclude-dir=vendor -A4 'llmapi\.ToolCall\{' . | grep -E 'Name:'
```

At each match that names a tool the test passed to `Chat` or `ChatLoop`, take the name from the `tools` argument the
mock `Turn` receives rather than writing it out: `tools[0].Name` when the test passes one tool, otherwise the `Name` of
the tool whose `URL` equals the URL the test passed, e.g. `calculatorapi.Arithmetic.URL()`, also comparing `Method`
when the endpoints at that URL differ only by method. Do not match on the name's prefix: same-named endpoints share it,
and a long name is trimmed.

Tell the user that MCP clients which refer to the portal's tools by name, such as a permission allow-list, need the
new names, and that `Chat` and `ChatLoop` now reject a tool URL with query arguments with a `400`.

#### 3f. Inline Named Constants in `definition.go` Fields (Grep-Guided)

`genservice` reads `definition.go` without evaluating it. It used to generate a field set from a named constant or
variable as if the field were unset, so a config's `Validation`, `Default` or `Secret` could be silently dropped,
and it now fails instead. Find those fields:

```bash
find . -path ./vendor -prune -o -name definition.go -path '*api/definition.go' -print \
  | xargs -r grep -HnoE '\b(Method|Route|RequiredClaims|Default|Validation|OTelName|Secret|Callback|Manual|Observable|LoadBalancing|Kind|Tags|Labels|Buckets|TimeBudget|Interval):\s*[A-Za-z_][A-Za-z0-9_.]*' \
  | grep -vE ': *(true|false|define\.[A-Za-z]+|time\.[A-Za-z]+)$'
```

Replace the name at each match with its literal value, e.g. `Validation: rule` with `Validation: "int [1,]"` where
`const rule = "int [1,]"`. Step 2's `genservice` names any field it still cannot read, such as a slice literal with a
named element; inline those the same way. Tell the user if a field was a `Validation` or `Secret` setting, since the
generated code was missing it before this release: the microservice did not validate that config, or logged its
value as a non-secret.

### Step 4: Phase 2 - Chain to the Next Release, or Finish

Find the next release to apply: from `go list -m -versions github.com/microbus-io/fabric`, the smallest published version `NEXT` in the range `DEST < NEXT <= TARGET` (semver). The upper bound `<= TARGET` is what stops the chain from overshooting a user-supplied `TARGET`.

**If there is no such `NEXT`** the chain is complete - either `TARGET` is at or below `DEST`, or no published release lies between `DEST` and `TARGET`. The correctness gate is `go vet`, which already passed at every increment including this one - it is deterministic and always runnable locally. As a final behavior check, run the tests where feasible:

```shell
go test ./...
```

- **Tests can't run here, or are known-flaky / need external services:** say so and rely on the `go vet` gate; the upgrade stands.
- **Tests pass:** the upgrade is confirmed.
- **Tests fail:** triage each failure rather than declaring success or failure blindly.
  - *Caused by a migration* (a test referencing a removed or renamed symbol, an incompletely migrated call site): fix it - that is finishing the migration - and re-run.
  - *Not clearly the migration's doing* (a deliberate `// TODO:` a migration left to fill, or a pre-existing / environmental failure): report it and ask the user how to proceed - fix it together, accept the upgrade with the failure recorded, or roll back. Do not silently declare success on failures you have not explained.

If `CURRENT` is still below `TARGET` here, `TARGET` names no published release the chain could reach (for example a version that was never published); say so and leave the project at `CURRENT`.

**If `NEXT` exists**, hand off to it. Install `NEXT`'s agent rules and skills - which include `NEXT`'s copy of this skill (`NEXT` already carries its `v` prefix, e.g. `v1.46.0`):

```shell
git clone --depth 1 --branch NEXT https://github.com/microbus-io/fabric temp-clone
rm -rf .claude/rules/{auth.txt,microbus.md,python.txt,sequel.txt,workflows.txt}
rm -rf .claude/skills/{microbus,python,sequel,upgrade}
cp -r temp-clone/.claude .
rm -rf temp-clone
```

(Removing the fabric-managed rules files and skill groups before the copy purges anything `NEXT` dropped; `cp` overwrites and adds but never deletes. Rules and skills the project added of its own are left untouched.)

**CRITICAL**: The copy just overwrote this skill on disk with `NEXT`'s copy. Now **Read** `.claude/skills/microbus/upgrade-microbus/SKILL.md` (the new content) and follow it from Step 1, **carrying the same `TARGET` forward** - if the user supplied a specific `TARGET`, it stays the `TARGET` for `NEXT` and every later hop; only an unspecified `TARGET` defaults to "latest". Do not continue from this in-context copy, because `NEXT`'s `SOURCE`/`DEST` and migration are what must run next. `CURRENT` is now `DEST`, which is `NEXT`'s `SOURCE`, so `NEXT`'s Phase 1 fires and advances one more increment. The chain ends at the hop that finds no `NEXT` in range.
