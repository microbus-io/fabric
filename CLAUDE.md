This repository is the **Microbus framework** itself - the foundation that downstream application projects import and build on. You are working on framework internals, not on an application built with the framework.

## Two kinds of code in this repo

1. **Framework packages** - `connector/`, `service/`, `application/`, `frame/`, `httpx/`, `pub/`, `sub/`, `cfg/`, `env/`, `lru/`, `dlru/`, `openapi/`, `trc/`, `mtr/`, `define/`, `setup/`. These are library code consumed by every Microbus application. Changes here affect all downstream projects. The packages under `internal/` (`transport/`, `utils/`, `mem/`, `keystore/`) are framework plumbing that downstream projects cannot import.

2. **Microservices built with the framework** - `coreservices/`, `devservices/`, and `exampleservices/` contain
   microservices that follow the same conventions as any downstream application. When working in these directories,
   follow the patterns and skills described in `.claude/rules/microbus.md`.

## Working on framework packages

- **Public API surface matters.** Exported types, functions, and interfaces in framework packages are consumed by downstream projects. Avoid breaking changes to exported signatures.
- **Plumbing goes under `internal/`.** A package that only the framework itself uses belongs under `internal/`,
  where Go keeps downstream projects from importing it, so its API can change without a migration. Moving a package
  out of `internal/` makes it public API. `transport` stays internal until pluggable transports are designed.
- **Generated code and skill templates never import `internal/`.** They compile inside downstream projects, where an
  internal import fails. genservice's `TestNoInternalImports` checks the generated files.
- **`connector/`** is the backbone - it implements the messaging bus, subscriptions, lifecycle, and configuration machinery that every microservice relies on.
- **`service/`** declares the interfaces that the connector implements, such as `service.Service` and its parts, which
  code uses to accept any microservice.
- **`application/`** handles microservice orchestration, startup/shutdown sequencing, and the test harness (`RunInTest`).
- **Tests** for framework packages are standard Go unit tests (`go test ./connector/...`). Microservices in
  `coreservices/`, `devservices/`, and `exampleservices/` use the microservice integration test pattern.

## Working on coreservices/, devservices/, and exampleservices/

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

## Releases

A release ships the upgrade skill, the release notes and the updates to the documentation site, as `RELEASING.md`
describes. Read it before working on the `upgrade-microbus` skill or the release notes.

## Working on code

- **Tests run on the transport their environment selects.** A test uses the short-circuit transport by default, or
  NATS when `nats-server` runs separately and `MICROBUS_SHORT_CIRCUIT=0` disables the short-circuit transport, as CI
  does. Write a test to pass on both wherever it can, rather than starting a NATS server of its own. A test that needs
  a server it controls, such as one that shuts the server down, authenticates or counts its clients, or configures
  accounts, may start one with `natsserver.NewServer` and point the transport at it through the environment, which
  keeps it from running in parallel.
- **A test that listens on a TCP port uses a fixed port of its own,** from a range that its package alone uses, below
  the ephemeral ranges: 21000-21099 for the SMTP ingress, 22000-22099 for the HTTP ingress and 23000-23099 for the chatroom
  example. A port taken from `:0`
  and closed can be given to another process of the test run before the test listens on it, and on macOS the test's
  wildcard listen then still succeeds while another process holds the port on `127.0.0.1`, which takes its traffic.

## Values in a context need approval

Do not pass a value in a `context.Context`, with `context.WithValue` or a helper around it, without the user's approval. It is an
anti-pattern: the value goes from one place to another without showing in any signature. Explain what has to get where, propose
another way, and ask. The frame and the tracing span are in the context already.

## Open findings

**All open findings of this repository stay local**, since its source code is public. Record each one in the
`TODO.local.md` of its directory, whether it is about security or not, and do not create a `TODO.md`. Framework packages
have a `TODO.local.md` as microservices do. The rules for the files are in `.claude/rules/todo.txt`.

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

Write as one experienced engineer explaining something to another: plainly and precisely, without dumbing it down. The
baseline is the [Google developer documentation style guide](https://developers.google.com/style). Address the reader as
"you", use the active voice and the present tense, and put a condition before the instruction that depends on it. Keep
the technical terms that the reader knows, and replace those that come from the implementation with what they mean to
the reader.

This applies in full to external prose: the documentation site, which is maintained apart from this repo, the release
notes, the READMEs and the godoc of exported identifiers. Rules, skills and package `CLAUDE.md` files are written for
agents and can be denser, but are held to the three habits below as well.

### Three habits that make prose cryptic

A sentence that has to be read twice usually has one of these. When editing, fix that sentence and leave alone the ones
that read well.

- **Qualifiers piled up at the end.** Work each one into the sentence where it belongs, or give it a sentence of its own.
  - No: "Once connected, a microservice reconnects for as long as it takes, also when its credentials are refused, such
    as for having expired."
  - Yes: "Once connected, a microservice never stops trying to reconnect, even if NATS rejects its credentials."
- **"It", "one" or "that" with nothing clear to point to.** Repeat the noun instead.
  - No: "Both only refused any value. One that is still set is now ignored."
  - Yes: "Setting either config kept the ingress from starting. A leftover setting is now ignored."
- **A consequence left for the reader to work out.** Say what happens, and to whom.
  - No: "A negation such as `!(a==b)` is therefore true then."
  - Yes: "`!(a==b)` is true when both claims are missing, so it can admit an actor that it was meant to refuse."

Do not fix these by chopping the text into a string of short rules, as in "If this, do this. This does that, except if
this", which reads like a program rather than an explanation. Let sentences connect cause and effect, and do not explain
what the reader already knows.

When you reword a technical claim, check against the code that it still says who it applies to, when it applies, what
happens by itself, and what the reader has to do. Keep defaults, exceptions and what happens on failure. A plainer
sentence easily becomes an absolute one, such as "every microservice needs X" when only some do. If a page summarizes
another, check that the two agree.

Match the prose to the page's job. A landing page leads with what the reader can build. A tutorial says what to do and
what the reader should see. A runbook says when to act and how to verify the result. A mission statement keeps its
author's point of view.

### Doc comments

The godoc of exported identifiers follows [Go's guide to doc comments](https://go.dev/doc/comment) in its form, which
wins over the rest of this section where the two differ:

- **Start with the name of the identifier,** in a complete sentence that stands on its own, since package listings show
  only that sentence: "JoinHostAndPath joins the path to the hostname". Use "reports whether" for a boolean result. Address
  the reader as "you" only after it, for what the caller has to do.
- **Say what the signature does not:** the errors that a caller can check for, what a zero or nil argument does, whether
  the caller has to close or cancel something, and whether it is safe for concurrent use, if that is not what the reader
  would assume. Leave out what the signature already says.
- **Say "is an error" of an argument that an option refuses,** since the error surfaces later, from the function that takes
  the option.
- **Comment on an exported field only if its name and type do not say enough.**
- **Each comment stands on its own.** Repeat a fact that the reader needs rather than send them to the comment of another
  identifier, even if the two then overlap.
- **Godoc is not markdown.** Backticks, bold and `[text](url)` show up literally. Indent a code block, and start the
  items of a list with an indented dash.
- **Link another identifier as `[Name]`, `[Type.Method]` or `[pkg.Name]`** where the reader would want to follow it, and
  not at every mention. A link to another package works only if the file imports it: otherwise write the plain name, such
  as Connector.Subscribe.
- **Mark a deprecated identifier with a paragraph of its own that starts with `Deprecated:`** and names the replacement,
  so that tools recognize it.

### Conventions

These win over the style guide where the two differ:

- **No em-dashes.** Use a comma, a period or a colon.
- **Title Case for the headings of the documentation site,** where the style guide asks for sentence case.
- **Link text is a description, not a path.** A markdown link's display text must describe what the reader will find at the destination. `[../../cmd/gencreds](../../cmd/gencreds)` is wrong because the display text is just the file path. Write `[gencreds](../../cmd/gencreds)` instead, using the tool's name or a short noun phrase. Wrapping a canonical name in code formatting (e.g. `` [`gencreds`](../../cmd/gencreds) ``) is fine when the name is the most natural descriptor.
- **No link-stuffing.** Cross-references should be woven into sentences that genuinely advance the reader's understanding, not appear as subjects of weak announcement verbs. "For X, see [Y](z)." is the most obvious form, but "[Y](z) covers X" and "[Y](z) walks through X" and "[Y](z) has the details" are the same anti-pattern in disguise: the link title is the subject and the verb is just a filler signal that another doc exists. Either integrate the link as a noun in a substantive sentence ("...which is what makes [interservice ACL](z) work end-to-end"), or remove the cross-reference and trust the reader to follow the load-bearing link in surrounding prose. If a sentence's only function is to announce another doc, delete the sentence.
- **Prefer "microservice" over "service".** When referring to a Microbus microservice (a unit with its own hostname and code), always use "microservice", not the bare "service". Compounds like `service-to-service`, `cross-service`, `per-service`, `single-service`, `service mesh` are established terms and stay as-is. Standalone references ("this service", "every service", "the service's hostname") should be rewritten to use "microservice".
- **Use "source code" or "code", not bare "source".** The bare word "source" is ambiguous (it collides with the `<src>` segment in NATS subjects, with "source" as a verb meaning to fetch, and with `git source`). When referring to a microservice's program source, write "source code" or "code". The verb form ("to source claims from a backend") stays as-is.
- **"Upstream" calls "downstream", between microservices.** A microservice is upstream of those that it calls. Do not use
  either word for anything outside the application, where proxies use them the other way around: name it instead, such
  as the remote server, the API or the provider.
- **Quote `PUB` and `SUB` in backticks.** When referring to the NATS ACL verbs, format `PUB` and `SUB` in backticks. They are wire-protocol tokens, not English words. Inside a larger backticked subject pattern (e.g. `` `PUB <plane>.safe...` ``) the surrounding backticks already cover them, so no extra formatting is needed.
- **Wrap lines at 120 characters, not 80.** Applies to `.go`, `.md`, and other text files in the repo. Long lines are fine when they aid readability (a single godoc sentence, a table row, a URL), but soft-wrap prose and multi-clause expressions at the 120-column boundary rather than the older 80-column convention.

## Commits

- **Do not add a co-author line to commit messages.** Never add a `Co-Authored-By:` trailer, or any other AI
  attribution, to a commit.
