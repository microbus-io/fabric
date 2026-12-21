---
name: review-changes
description: Reviews the Microbus microservices that a branch, uncommitted work or the commits since a given one change, one by one and for their effect on the architecture. Use when the user asks to review changes, a diff, a branch, or what changed since a commit or a tag of a Microbus project, such as before a merge, a commit or a release.
license: Apache-2.0
metadata:
  author: microbus.io
---

This skill composes the two review skills over a diff. It does not re-implement their checks - it resolves *what*
changed, then drives `review-microservice` per changed microservice and `review-architecture` scoped to the changed
set. The separation of concerns between the two is deliberate: per-microservice internals come from
`review-microservice`, cross-cutting concerns from `review-architecture`, and this skill must not duplicate either.

## Workflow

Copy this checklist and track your progress:

```
Change review:
- [ ] Step 1: Resolve the diff scope
- [ ] Step 2: Map changed files to microservices
- [ ] Step 3: Review each changed microservice
- [ ] Step 4: Architectural review scoped to the changed set
- [ ] Step 5: Consolidate the report
```

#### Step 1: Resolve the Diff Scope

Determine which files changed. The default depends on the current branch; an explicit argument overrides it.

First identify the current branch and the repository's default branch:
```shell
branch=$(git rev-parse --abbrev-ref HEAD)
git status --porcelain                          # staged, unstaged, and untracked (always part of the scope)
```
Use the repository's actual default branch if it is not `main` (check `git symbolic-ref refs/remotes/origin/HEAD`
or `git remote show origin`); substitute it for `main` below.

- **On a feature branch (not the default branch)** - the default. Review the whole branch plus uncommitted work,
  the pre-merge review:
  ```shell
  base=$(git merge-base main HEAD)
  git diff --name-only "$base" HEAD             # committed on this branch
  ```
  Union that with the working-tree list.
- **On the default branch (`main`)** - there is no feature branch to diff, so default to the changes since the last
  tagged release, plus uncommitted work:
  ```shell
  tag=$(git describe --tags --abbrev=0 2>/dev/null)
  git diff --name-only "$tag" HEAD              # only if a tag was found
  ```
  If `git describe` finds no tag (empty output / non-zero exit), fall back to reviewing the **uncommitted work
  only**.
- **`uncommitted` argument** - regardless of branch, narrow to just the working tree (`git status --porcelain`,
  including untracked files) and skip any committed-diff.
- **`since <commit>` argument** - regardless of branch, review the changes made after that commit, tag or branch, plus
  uncommitted work. The commit itself is not included:
  ```shell
  base=$(git merge-base <commit> HEAD)          # the commit itself, if it is in the history of HEAD
  git diff --name-only "$base" HEAD
  ```
  Union that with the working-tree list. If git does not know the commit, say so and stop, rather than fall back to
  another mode.

If the resolved file list is empty, report that there is nothing to review and stop.

State the mode (branch-vs-default, since-last-release, since-commit, or uncommitted-only), the base commit or tag, and the
resolved file list to the user before proceeding.

#### Step 2: Map Changed Files to Microservices

For each changed file, walk up the directory tree to the nearest ancestor containing a `manifest.yaml` - that
directory is the owning microservice. Collect the distinct set of changed microservices.

Then read the diff of each one, its uncommitted and untracked files included, and decide how much of a review it needs:

| What changed | Review |
| --- | --- |
| Nothing but the cosmetic changes below | Skip |
| Only `*_test.go` files other than `mock_test.go`, with or without cosmetic changes | Tests only |
| Anything else, or if in doubt | Full |

These changes are cosmetic:

- documentation, such as `CLAUDE.md`, `PROMPTS.md`, `TODO.md` and the diagrams of workflows
- comments and formatting in Go code, other than directives such as `//go:embed` and `//go:build`
- the `Version` const in `definition.go`
- the generated files `client.go`, `intermediate.go`, `mock.go`, `mock_test.go` and `manifest.yaml`, if
  `go run github.com/microbus-io/fabric/cmd/genservice -check <microservice dir>` finds them up to date. If it does not,
  they may have been edited by hand, so review the microservice in full.

A change to a file under `resources/`, to Python code or to `go:embed` is never cosmetic.

Also note, separately from that set:

- Changes to `main/main.go`, `config.yaml`, `env.yaml`, or `main/topology.mmd` - these are application-composition
  changes that feed the architectural review in Step 4 even when no microservice directory changed.
- Changes to framework packages (`connector/`, `service/`, `application/`, and the other library packages listed in
  the repository's root `CLAUDE.md`). These are out of scope for this skill, which reviews microservices. List them
  so the user knows they were seen and skipped, and suggest a plain code review for them.

Present the changed microservices, each with its level of review and the reason for one that is skipped or limited to
tests, and the out-of-scope list. Review a skipped one nonetheless if the user asks. If nothing is left to review but
composition files changed, proceed to Step 4 only. If they did not change either, report that and stop.

#### Step 3: Review Each Changed Microservice

For each microservice that needs a full review, run the `review-microservice` skill's full workflow on that directory,
one microservice at a time, in this context. Do **not** launch subagents to review microservices in parallel unless
the user explicitly asks to run the reviews concurrently or asks for a faster review; the default is sequential and
in-context. Review the **whole** microservice, not only its changed files - a
change frequently breaks or leaves stale something elsewhere in the same directory (a new endpoint that should have
updated a shared helper, a renamed field a sibling handler still reads, a test that no longer covers the new path).

For a microservice that needs only its tests reviewed, run Steps 1, 5, 13, 14 and 15 of `review-microservice`. Look in the
diff for checks that were removed or weakened, and tests that were deleted or skipped: find out whether the behavior that
they pinned still holds, and review the microservice in full if it does not.

Each review records its findings, those that the change introduced included. Fixing the ones in `TODO.md` removes their
entries before the merge, and what is left shows in the change for its reviewer.

When ranking findings, put the ones that touch changed lines first; whole-service findings that predate this branch
come after, labelled as pre-existing so the reader can tell regressions from latent issues.

Keep each microservice's findings under its own heading for the consolidated report.

#### Step 4: Architectural Review Scoped to the Changed Set

Build the full system map using Step 1 of `review-architecture`, then focus cross-cutting checks on the
microservices that had a full review and their immediate graph neighbors. Skip this step if there are none and no
composition file changed. Use caller-to-callee edges, event hooks, and workflow calls
from the Go source code or a fresh topology, and confirm the affected relationships at their call sites. Include
the neighbors of a removed edge by checking its code at the comparison base.

Prioritize new call cycles, changes to call edges, event pairing and feedback, boundaries that moved between
microservices, changes to startup order, and cross-service workflow wiring. When exposed features change, run
`go run github.com/microbus-io/fabric/cmd/genservice -check <microservice dir>` to confirm the generated files
match `*api/definition.go`; it exits 2 when any is out of date. Report system-wide issues introduced or worsened
by the change.

#### Step 5: Consolidate the Report

Merge the per-microservice reports from Step 3 and the scoped architectural report from Step 4 into one document.
De-duplicate: if the same underlying issue surfaced in both a per-service and the architectural pass, keep the more
specific statement once and drop the other, along with its entry. Order everything by priority, P0 first,
and within a priority put change-introduced findings ahead of pre-existing ones.

```markdown
# Change Review

## Summary
Scope (branch-vs-default, since-last-release, since-commit, or uncommitted-only), the base commit or tag, the changed
microservices, those skipped or limited to tests and why, and out-of-scope changes noted. Overall assessment and the count of findings by priority.

## Per-Microservice Findings

### {hostname}
(the review-microservice report for this microservice, change-introduced findings first)

(repeat for each changed microservice)

## Architectural Findings
(the review-architecture report, scoped to the changed set and its neighbors)

## Private Findings
The IDs of the findings that are only in `TODO.local.md`, which nobody else sees, and a suggestion of where to file them.
Omit this section if the project keeps all its findings there.

## Conclusion
Prioritized action items, change-introduced issues first.
```

Present the consolidated report to the user, and suggest the `fix-microservice` skill to fix the findings.
