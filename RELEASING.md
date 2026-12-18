# Releasing Microbus

A release of fabric ships three things beside its code: the upgrade skill, which migrates a project to it, the release
notes, and the updates to the documentation site. Each is written once the changes it describes are on the main branch,
and the release notes and the documentation site are published only when the release is cut, so that neither
describes behavior that is not yet released.

## Dependencies

Before a release is cut, its dependencies are brought up to date, so that a project that upgrades gets current versions
of what fabric pulls in, security fixes included:

```shell
go get -u -t ./...
go mod tidy
```

Then run `go vet ./...` and the whole test suite under `-race`, and again over NATS, since a new version of the NATS
client or server, or of the OpenTelemetry SDK, can change behavior that only the tests of the transport and the
connector show. Commit the update on its own, so that a regression it brings can be told from the release's other
changes, and reverted without them.

The sweep updates the modules of the Microbus project too, such as Dwarf, Sequel and errors. Read the release notes of
each new version of them: a new Dwarf can need an upgrade of the foreman's databases, and a change of theirs that a
project sees is described in the release notes and, when it needs an edit, in the upgrade skill's migration. The release
notes end their other changes with a line that lists the notable dependencies and their versions.

## The upgrade skill

Every release ships exactly one upgrade skill, [upgrade-microbus](.claude/skills/upgrade-microbus), and it is
self-propagating: its Phase 1 pins `go.mod` to `DEST` and migrates a project by the single increment `SOURCE -> DEST`,
and its Phase 2 installs the next release's `.claude` from git and runs that release's copy of the same skill, chaining
one increment at a time until it reaches the target. There is no separate orchestrator and no numbered per-version
skills.

The skill is two files, beside any Go tool its migration ships. `SKILL.md` holds the machinery, which is the same in
every release, and `migration.md` holds what differs: the release constants and the migration. Everything in the
skill's folder ships into every project that upgrades, so guidance for the release's author, such as this file, stays
out of it.

`migration.md` stays at the root of the skill's folder, rather than in `references/`: the handoff of v1.52.0 looks for
it there, and finding none, installs no skills.

**Cutting a release replaces `migration.md` and the migration's Go tools, and nothing else:**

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
   - a transform that must parse or synthesize Go ships as a small Go program **in the skill's `scripts/` folder**, run
     with `go run ./.claude/skills/upgrade-microbus/scripts/<tool>.go`. It is versioned with the skill and deleted by
     the next release; migration tooling is per-skill, never central.

   Confine the migration to source edits, with one exception: a release that stops shipping a rules file deletes it in
   its migration, since the handoff only overwrites and adds the rules files that the release ships. If the release has
   no breaking change, the migration is empty, and the skill's whole job is the verification the machinery already runs.
   A migration never runs a generator or a verify step itself: Phase 1 regenerates the boilerplate and runs `go vet`,
   the deterministic compile gate the chain relies on, at every increment, and the hop that ends the chain runs `go
   test` once, as a best-effort check.

Leave `SKILL.md` alone; it is identical in every release. Target propagation (a target the user named is carried across
every hop, and only an unnamed one defaults to "latest") and self-propagation (Phase 2 overwrites the skill on disk
with the next release's copy and reads it again) are machinery, not per-release concerns.

The machinery leans on git for recovery rather than resuming. An upgrade starts from a clean working tree, so one that
stops partway leaves the tree dirty, and the next attempt stops there instead of finding `go.mod` already at `DEST`
and skipping the unfinished migration.

The handoff installs exactly what the next release ships, taken from the download rather than from a list in `SKILL.md`:
each of its rules files is overwritten, and the framework's skills in the project are deleted and replaced by its own,
so neither a skill it dropped nor a file dropped from inside a skill lingers. A list in `SKILL.md` would be the previous
release's list, since the previous release runs the handoff, and would never install a rules file or skill the next
release adds.

The handoff tells the framework's skills from a project's own, which share `.claude/skills`, by the line `author:
microbus.io` in the `metadata` of their `SKILL.md`. Every skill of the framework carries it, or the next upgrade would
take the skill for the project's own and stop. Nothing else under `.claude` is touched, and a project's own skill with
the name of a framework skill stops the handoff, before it changes anything, until the user renames it.

Each skill is a folder directly under `.claude/skills`, the only place where Claude Code discovers project skills, and
follows the [Agent Skills specification](https://agentskills.io/specification), which `TestSkills` of `cmd/geninit`
checks. Do not group the skills in subfolders: Claude Code would not load them, and the handoff would install each group
as if it were a skill.

A change to `SKILL.md` is deliberate and takes effect from the release that ships it. Each hop runs its own release's
copy, so the early hops of a project several releases behind still run older machinery, and the handoff must keep
working from every older copy: an older `SKILL.md` deletes the managed rules files and skill folders, copies the next
release's whole `.claude`, and reads its `SKILL.md`. A continued chain skips the steps that run only at its start,
such as Step 1, so such a step added to `SKILL.md` does not run when an older copy started the chain, and a migration
that needs it on the first hop after it was added runs it itself.

Two invariants keep the chain intact:

- **Every release ships the skill**, even a no-op one - the chain advances to "the next published version", so a
  release missing the skill would break it.
- **A skill runs only against its own release's world.** The previous hop installs `DEST`'s rules and skills before
  running this one, and Phase 1 pins `go.mod` to `DEST`, so every tool and skill a migration names (`genservice`,
  `add-microservice`, `regenerate-boilerplate`, ...) is that release's. A migration therefore needs no
  future-proofing.

## The release notes

The release notes are written for downstream developers, and are drafted as the changes land, in a git-ignored
`_RN-v<version>.md` at the root of the repo. They open with a title line and a paragraph that sums up the release,
then list its highlights, then its changes by topic: security, the larger changes each in a section of its own,
behavior changes, stability fixes and other changes. They end with the migration: what a user must do before
upgrading, such as backing something up or the order in which to deploy, and what the upgrade skill edits, asks and
tells. Every breaking change appears both there and in the skill's `migration.md`.

A change reworked by later commits is described as it is at release, not as the first commit made it.

## The documentation site

User-facing documentation lives on a documentation site maintained apart from this repo. A release updates the pages
its changes affect, including the upgrade page for anything a user must do before upgrading, such as a backup the
release notes ask for.

## The final pass

The drafts are written as the changes land, and a later commit can make them stale. Once the last change is on the main
branch, and before the release is cut, check all of the prose against the code:

- **The release notes and `migration.md`**, against every commit since the previous release. Look for a change that
  neither mentions, a breaking change that only one of them does, and a description of a design that a later commit
  reworked.
- **The whole documentation site**, not only the pages that the release edited, since a page that no one touched is the
  likeliest to be stale. Check the names, signatures, defaults and sample code against the code, and run the commands
  that a page has its reader rely on, such as a security audit or a CI gate.
- **The prose added since the previous release**, against the documentation conventions in `CLAUDE.md`: godocs,
  comments, `CLAUDE.md` files, rules and skills. Look for statements that the last changes made false, too.

The release notes and the release's page on the documentation site hold the same text. Edit the release notes, and carry
them over to the page.
