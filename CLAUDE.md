This repository is the **Microbus framework** itself - the foundation that downstream application projects import and build on. You are working on framework internals, not on an application built with the framework.

## Two kinds of code in this repo

1. **Framework packages** - `connector/`, `service/`, `application/`, `frame/`, `httpx/`, `pub/`, `sub/`, `cfg/`, `env/`, `lru/`, `dlru/`, `openapi/`, `trc/`, `setup/`, `workflow/`. These are library code consumed by every Microbus application. Changes here affect all downstream projects. The packages under `internal/` (`transport/`, `utils/`, `mem/`) are framework plumbing that downstream projects cannot import.

2. **Microservices built with the framework** - `coreservices/` and `exampleservices/` contain microservices that follow the same conventions as any downstream application. When working in these directories, follow the patterns and skills described in `.claude/rules/microbus.md`.

## Working on framework packages

- **Public API surface matters.** Exported types, functions, and interfaces in framework packages are consumed by downstream projects. Avoid breaking changes to exported signatures.
- **Plumbing goes under `internal/`.** A package that only the framework itself uses belongs under `internal/`,
  where Go keeps downstream projects from importing it, so its API can change without a migration. Moving a package
  out of `internal/` makes it public API. `transport` stays internal until pluggable transports are designed.
- **Generated code and skill templates never import `internal/`.** They compile inside downstream projects, where an
  internal import fails. genservice's `TestNoInternalImports` checks the generated files.
- **`connector/`** is the backbone - it implements the messaging bus, subscriptions, lifecycle, and configuration machinery that every microservice relies on.
- **`service/`** builds on `connector/` to provide the higher-level `Service` base type with convenience methods (`LogInfo`, `NewDistribCache`, `Now`, etc.).
- **`application/`** handles microservice orchestration, startup/shutdown sequencing, and the test harness (`RunInTest`).
- **Tests** for framework packages are standard Go unit tests (`go test ./connector/...`), not the microservice integration test pattern used in `coreservices/` and `exampleservices/`.

## Working on coreservices/ and exampleservices/

These directories contain microservices built using the framework. Treat them the same way you would treat microservices in a downstream application project:

- Follow all conventions in `.claude/rules/microbus.md`
- Use the skills in `.claude/skills/` for scaffolding and adding features
- Respect `MARKER` and `HINT` comments
- **`myserviceapi/definition.go` is the source of truth; `manifest.yaml` and the boilerplate are derived from it.** `cmd/genservice` regenerates `manifest.yaml`, `myserviceapi/client.go`, `intermediate.go`, `mock.go`, and `mock_test.go` from `definition.go` (the housekeeping skill runs it); never hand-edit those generated files, hand edits are overwritten. The manifest exists as a fast navigational map for coding agents - what a microservice exposes - so an agent can model the system without reading every file. After changing `definition.go`, regenerate rather than editing the derived files.
- **The generated `ToDo` interface in `intermediate.go` must stay an interface.** `NewIntermediate(impl ToDo)` takes an interface, not a concrete `*Service`, so one constructor serves both `*Service` in production and `*Mock` in tests; it is also the compile-time proof that both implement every handler. genservice derives it from the feature set, so there is nothing to hand-edit - but do not redesign the generator to take a concrete type, which would break mocking.

## The token minters are trust roots

The `Mint` endpoints on `access.token.core` and `bearer.token.core` sit on port `:666` and sign whatever claims the
caller supplies (only `iss`, `idp`, `iat`, `exp`, `jti` are stamped by the service). This is deliberate: it is what
makes claims enrichment and actor impersonation work. It also means any caller that can publish to `:666/mint` can
mint any claims, including administrative roles.

Do not try to secure a `Mint` endpoint by adding `requiredClaims` or an in-handler check that the caller already
holds some claim. That is circular: obtaining any verified claim requires a token, and issuing a token is exactly
what `Mint` does. A trust root cannot be gated by the credential system it roots. The only technical control is the
NATS `:666` `PUB` ACL, which `cmd/gencreds` grants a microservice solely because its source code calls a `:666`
endpoint; the operational controls (isolating trust-root microservices, and a CI allow-list that fails the build on
an unlisted `:666` grant) live in the production deployment guide's "Hardening the Trust-Root Tier" section, not in
framework code. The ingress token exchange is not a safer mint either: it verifies and issuer-pins the bearer token
and then passes its claims into `Mint` verbatim, so the access token is exactly as trustworthy as the bearer token,
and what each token carries is application policy rather than a framework-enforced invariant.

When reviewing or changing framework code, treat any new `:666` call site as a trust-root capability expansion, and
never rework a minter to gate itself on a claim.

## Authoring framework upgrade skills

Every fabric release ships exactly one upgrade skill, [upgrade-microbus](.claude/skills/microbus/upgrade-microbus),
and it is self-propagating: its Phase 1 pins `go.mod` to `DEST` and migrates a project by the single increment
`SOURCE -> DEST`, and its Phase 2 installs the next release's `.claude` from git and runs that release's copy of the
same skill - chaining one increment at a time until it reaches the target. There is no separate orchestrator and no
numbered per-version skills.

The skill is two files. `SKILL.md` holds the machinery, which is the same in every release, and `migration.md` holds
what differs: the release constants and the migration.

**Cutting a release replaces `migration.md` and nothing else:**

1. The **release constants** - set `SOURCE` to the immediately-preceding published release and `DEST` to the
   release being cut. The chain fires a hop's Phase 1 only when the project's version equals that hop's `SOURCE`,
   and it steps through every published version in order, so `SOURCE` must be the exact release before `DEST` (the
   latest patch included) or that hop's migration is silently skipped. Keep the form of the constants block, with
   `DEST   = vX.Y.Z` on a line of its own: the previous release's `SKILL.md` greps it to check that it downloaded
   the right release before it replaces anything.
2. **The migration** - the source edits that take a project from `SOURCE` to `DEST`, chosen by the nature of
   the change:
   - a pure rename is `sed`/`perl` in the skill;
   - a rewrite that needs judgment is a grep-guided manual step: grep the old shape, rewrite each site, and ask the
     user when the correct new shape is a design choice rather than mechanical;
   - a transform that must parse or synthesize Go ships as a small Go program **in the skill's own directory**, run
     with `go run ./<tool>.go`. It is versioned with the skill and deleted by the next release; migration tooling is
     per-skill, never central.

   Confine the migration to source edits, with one exception: a release that stops shipping a rules file or a skill
   folder deletes it in its migration, since the handoff only overwrites and adds what the release ships. If the
   release has no breaking change, the migration is empty - the skill's whole job is then the verification the
   machinery already runs: Phase 1's `go get @DEST` + `genservice` regeneration + `go vet`, and the
   chain-terminating `go test`.

Leave `SKILL.md` alone; it is identical in every release. In particular, **target propagation** (a user-supplied
target is carried across every hop, and only an unspecified target defaults to "latest") and **self-propagation**
(Phase 2 overwrites the skill on disk with the next release's copy and re-reads it) are machinery, not per-release
concerns. Phase 1 runs `genservice` + `go mod tidy` + `go vet` at every increment - `go vet` is the deterministic
compile gate the whole chain relies on - and runs no tests between versions. Phase 2's terminal branch runs
`go test` once, at `TARGET`, as a best-effort behavior check: a project whose tests are flaky or cannot run locally
still upgrades on the `go vet` gate. A migration never runs a generator or a verify step itself.

The machinery leans on git for recovery rather than resuming. An upgrade starts from a clean working tree, so one that
stops partway leaves the tree dirty, and the next attempt stops there instead of finding `go.mod` already at `DEST`
and skipping the unfinished migration; the user discards the leftovers with git and starts over. Phase 2 downloads
the next release into a temporary directory and changes nothing until the download succeeded and names the expected
`DEST`, so a failed download leaves the installed skills in place.

The handoff installs exactly what the next release ships, taken from the download rather than from a list in
`SKILL.md`: each of its rules files is overwritten, and each of its skill folders (`.claude/skills/<group>/<skill>`)
is replaced whole, so a file dropped from inside a skill does not linger. Nothing else under `.claude` is touched,
so a project's own rules and skills survive, even inside `.claude/skills/microbus`. A list in `SKILL.md` would be
the previous release's list, since the previous release runs the handoff, and would never install a rules file or
skill group the next release adds.

A change to `SKILL.md` is deliberate and takes effect from the release that ships it. Each hop runs its own release's
copy, so the early hops of a project several releases behind still run older machinery, and the handoff must keep
working from every older copy: an older `SKILL.md` deletes the managed rules files and skill folders, copies the next
release's whole `.claude`, and reads its `SKILL.md`.

Two invariants keep the chain intact:

- **Every release ships the skill**, even a no-op one - the chain advances to "the next published version", so a
  release missing the skill would break it.
- **A skill runs only against its own release's world.** The previous hop installs `DEST`'s rules and skills before
  running this one, and Phase 1 pins `go.mod` to `DEST`, so every tool and skill a migration names (`genservice`,
  `add-microservice`, `regenerate-boilerplate`, ...) is that release's. A migration therefore needs no
  future-proofing.

## Working on code

- **Tests run on the transport their environment selects.** A test uses the short-circuit transport by default, or
  NATS when `nats-server` runs separately and `MICROBUS_SHORT_CIRCUIT=0` disables the short-circuit transport, as CI
  does. Write a test to pass on both wherever it can, rather than starting a NATS server of its own. A test that needs
  a server it controls, such as one that shuts the server down, authenticates or counts its clients, or configures
  accounts, may start one with `natsserver.NewServer` and point the transport at it through the environment, which
  keeps it from running in parallel.

## Documentation conventions

Every piece of prose is written for one of three readers. Know which before you write.

- **Downstream developers** read the godoc of exported identifiers, the READMEs, and the docs site. Write these about
  the public API: what it does, when to use it, and what it guarantees. Do not name unexported identifiers, `internal/`
  packages, source files or internal mechanics, which that reader cannot see.
- **Downstream coding agents** read the same, plus `.claude/rules/` and the skills, which ship into every project,
  and the code that `genservice` and the skill templates generate. Write these about building with the framework, at
  the altitude of godoc.
- **The framework's coding agent**, working on fabric, reads the package `CLAUDE.md` files and the comments on
  unexported code. These may name internals freely, and are where design rationale and pitfalls belong.

The split repeats inside `internal/`, one level down: an internal package's godoc is written for the framework code
that uses it (what it is for, how to drive it, what is safe to call concurrently), and its `CLAUDE.md` for an agent
working on the package.

- **A package's `CLAUDE.md` is an overview of its design and the rationale the code does not show.** It orients a
  coding agent: what the parts are, how they fit, and why a choice that is not obvious was made. It does not restate
  what the code says plainly, such as which lock a check runs under. Be selective: a sentence earns its place by
  telling the reader something they could not get from reading the code.
- **Comments explain the API, not the rationale.** A comment on a function, type, or field describes what it is and
  how to use it. Design rationale belongs in the package's `CLAUDE.md`. Default to one short sentence, do not restate
  what well-named identifiers already convey, and do not refer to the task, caller or fix that prompted it.
- **One explanation per invariant.** Say a thing once, in the package that owns it, and refer to it from elsewhere.
  When a change touches an invariant explained in more than one place, fold the copies together in the same commit.
  Copies drift until they contradict each other.
- **Describe what is, never what changed.** Every comment and `CLAUDE.md` line states the design as it stands. Do
  not write "X used to be Y", "this replaced Z" or "no longer". Git holds the history, and prose that retells it is
  wrong after the next change.
- **Record the footgun, not the change.** A rejected or removed design earns a place only when it is a trap the next
  person would walk into, written as a standing constraint with its evidence. The test is whether a reader who never
  saw the old code could act on the sentence.
  - Yes: "Do not give the teardown a budget of its own: each group reached after the deadline would overrun it by 2
    seconds, and six groups would pass Kubernetes' SIGKILL."
  - No: "The teardown used to run on `context.WithoutCancel` with 2 seconds of its own."
- **No prose refers to anything not checked in.** Uncommitted working documents,
  their item numbers, review findings and conversations are invisible to every later reader. Cite the failure mode,
  the number or the measurement itself.
- **No unmeasured performance claims.** Do not call something fast, cheap or sub-millisecond without a measurement,
  and give the measurement when you make the claim.
- **A rename or removal updates the prose that names it,** in every package, since the compiler does not read prose.
- **Use `//` for short, single-paragraph comments.** Switch to `/* */` block comments only when the comment spans
  multiple paragraphs or contains an example.
- **No trailing period on short one-liner inline comments.** A code-block comment that is a label or fragment (e.g.
  `// Locality-aware routing`) ends without a period. Godoc comments on declarations, and any comment that is a
  complete sentence, keep their terminal punctuation.

## Writing prose

User-facing documentation lives in the separate [`microbus-io/cloudflarepages`](https://github.com/microbus-io/cloudflarepages) repo, served at [docs.microbus.io](https://docs.microbus.io). When writing prose in this repo - READMEs, `CLAUDE.md` files, code comments - the following conventions apply:

- **Link text is a description, not a path.** A markdown link's display text must describe what the reader will find at the destination. `[../../cmd/gencreds](../../cmd/gencreds)` is wrong because the display text is just the file path. Write `[gencreds](../../cmd/gencreds)` instead, using the tool's name or a short noun phrase. Wrapping a canonical name in code formatting (e.g. `` [`gencreds`](../../cmd/gencreds) ``) is fine when the name is the most natural descriptor.
- **No link-stuffing.** Cross-references should be woven into sentences that genuinely advance the reader's understanding, not appear as subjects of weak announcement verbs. "For X, see [Y](z)." is the most obvious form, but "[Y](z) covers X" and "[Y](z) walks through X" and "[Y](z) has the details" are the same anti-pattern in disguise: the link title is the subject and the verb is just a filler signal that another doc exists. Either integrate the link as a noun in a substantive sentence ("...which is what makes [interservice ACL](z) work end-to-end"), or remove the cross-reference and trust the reader to follow the load-bearing link in surrounding prose. If a sentence's only function is to announce another doc, delete the sentence.
- **Prefer "microservice" over "service".** When referring to a Microbus microservice (a unit with its own hostname and code), always use "microservice", not the bare "service". Compounds like `service-to-service`, `cross-service`, `per-service`, `single-service`, `service mesh` are established terms and stay as-is. Standalone references ("this service", "every service", "the service's hostname") should be rewritten to use "microservice".
- **Use "source code" or "code", not bare "source".** The bare word "source" is ambiguous (it collides with the `<src>` segment in NATS subjects, with "source" as a verb meaning to fetch, and with `git source`). When referring to a microservice's program source, write "source code" or "code". The verb form ("to source claims from a backend") stays as-is.
- **Quote `PUB` and `SUB` in backticks.** When referring to the NATS ACL verbs, format `PUB` and `SUB` in backticks. They are wire-protocol tokens, not English words. Inside a larger backticked subject pattern (e.g. `` `PUB <plane>.safe...` ``) the surrounding backticks already cover them, so no extra formatting is needed.
- **Wrap lines at 120 characters, not 80.** Applies to `.go`, `.md`, and other text files in the repo. Long lines are fine when they aid readability (a single godoc sentence, a table row, a URL), but soft-wrap prose and multi-clause expressions at the 120-column boundary rather than the older 80-column convention.

## Commits

- **Do not add a co-author line to commit messages.** Never add a `Co-Authored-By:` trailer, or any other AI
  attribution, to a commit.
