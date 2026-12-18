---
name: upgrade-microbus
description: Upgrades a project to a newer version of Microbus, one release at a time, migrating its code. Use when the user asks to upgrade or update Microbus or the framework, to the latest or to a named version.
license: Apache-2.0
metadata:
  author: microbus.io
---

**CRITICAL**: Do NOT explore or analyze the project unless a migration step tells you to. This skill is self-contained.

**CRITICAL**: This skill is self-propagating. It migrates the project by exactly one version increment (Phase 1), then replaces itself on disk with the next release's copy of this same skill and runs that (Phase 2). This file holds the machinery, which is the same in every release. What differs from release to release, the `SOURCE` and `DEST` versions and the migration between them, is in `migration.md` next to this file.

## Workflow

Copy this checklist and track your progress:

```
Upgrade Microbus:
- [ ] Step 1: Check that the upgrade can be rolled back
- [ ] Step 2: Read SOURCE and DEST, and the CURRENT and TARGET versions
- [ ] Step 3: Phase 1 - apply this release's increment (SOURCE -> DEST)
- [ ] Step 4: Phase 2 - chain to the next release, or finish
```

### Step 1: Check That the Upgrade Can Be Rolled Back

Skip this step when continuing a chain from a previous hop (Step 4).

An upgrade edits source files, `go.mod`, and the rules and skills under `.claude`, and it can stop partway. It starts
from a clean working tree, so that git can undo all of it:

```shell
git status --porcelain
```

- **No output:** proceed.
- **Output:** stop and show it to the user. Ask them to commit or stash their changes before upgrading. If the
  changes are left from an earlier upgrade that did not finish, its migration may be half done, and running again on
  top of it can skip the rest: offer to discard them with git and start over, and do so only if the user agrees.
- **Not a git repository:** tell the user that the upgrade cannot be rolled back if it fails, and proceed only if they
  agree.

If a later step fails and cannot be completed, tell the user that restoring the working tree with git returns the
project to where it started.

### Step 2: Read SOURCE and DEST, and the CURRENT and TARGET Versions

Read `migration.md` in this skill's directory. Its release constants give **`SOURCE`**, the version this release
upgrades from, and **`DEST`**, this release's own version.

Read the `github.com/microbus-io/fabric` version from `go.mod`; call it **`CURRENT`**. If the dependency is absent, this is not a Microbus project; exit.

Determine the **`TARGET`**. In order of precedence: the `TARGET` carried forward from the previous hop of the chain (see Step 4); the version the user named when starting the upgrade; or, if the user asked only to update or go to "latest", the latest published version:

```shell
go list -m -versions github.com/microbus-io/fabric
```

The versions are listed oldest to newest. A user-supplied `TARGET` is fixed for the whole run: carry it across every hop and do not silently re-derive it as "latest" on a later hop. If `CURRENT` is already `TARGET` (or newer), there is nothing to do; exit.

### Step 3: Phase 1 - Apply This Release's Increment (SOURCE -> DEST)

If `CURRENT` is not equal to `SOURCE`, skip straight to Step 4. (This happens on the very first hop: the project's installed copy of the skill is `CURRENT`'s own release, so its `DEST` equals `CURRENT` and its `SOURCE` is one behind - Phase 1 has nothing to do, and its only job is to bootstrap the chain in Step 4.)

Otherwise the project is exactly one version behind this release. Migrate it:

1. Pin the framework to `DEST`:

   ```shell
   go get github.com/microbus-io/fabric@DEST
   ```

2. Apply the migration in `migration.md`.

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

**If `NEXT` exists**, hand off to it. Install `NEXT`'s agent rules and skills, which include `NEXT`'s copy of this skill. Run the commands as one script, with `NEXT` replaced by its version (it already carries its `v` prefix, e.g. `v1.46.0`):

```shell
tmp=$(mktemp -d)
if git -c advice.detachedHead=false clone --quiet --depth 1 --branch NEXT https://github.com/microbus-io/fabric "$tmp"; then
  if grep -sqE '^DEST *= *NEXT$' "$tmp/.claude/skills/upgrade-microbus/migration.md"; then
    ok=1
    tag='^  author: microbus\.io[[:space:]]*$'
    for src in "$tmp"/.claude/skills/*/; do
      dst=".claude/skills/$(basename "$src")"
      if [ -f "$dst/SKILL.md" ] && ! grep -qE "$tag" "$dst/SKILL.md"; then
        echo "$dst is the project's own skill, and has the name of a skill of NEXT"
        ok=0
      fi
    done
    if [ "$ok" = 1 ]; then
      mkdir -p .claude/rules && cp "$tmp"/.claude/rules/* .claude/rules/ || ok=0
      for dst in .claude/skills/*/; do
        if grep -sqE "$tag" "${dst}SKILL.md"; then rm -rf "$dst" || ok=0; fi
      done
      for src in "$tmp"/.claude/skills/*/; do
        dst=".claude/skills/$(basename "$src")"
        { rm -rf "$dst" && mkdir -p "$dst" && cp -R "$src". "$dst"; } || ok=0
      done
    fi
    [ "$ok" = 1 ] && echo "Installed the rules and skills of NEXT. Next, read .claude/skills/upgrade-microbus/SKILL.md"
  fi
fi
rm -rf "$tmp"
```

The script changes nothing until the download succeeded and its `migration.md` names `NEXT` as its `DEST`. It then overwrites each rules file that `NEXT` ships, deletes the framework's skills, which are the ones with `author: microbus.io` in the `metadata` of their `SKILL.md`, and installs those of `NEXT`. Nothing else under `.claude` is touched, so the project's own rules and skills stay as they are. A rules file that `NEXT` no longer ships is not removed here; `NEXT`'s migration removes it.

If the script reports that a skill of the project's own has the name of a skill of `NEXT`, it changed nothing. Ask the user for another name, rename the skill's folder and the `name` in its `SKILL.md`, and run the script again.

If the script does not print the confirmation for any other reason, stop and tell the user what failed. A failed download changes nothing, so the handoff can be run again, for example after a network error, and so can a copy that failed partway.

**CRITICAL**: The copy just installed `NEXT`'s copy of this skill, over this file. Now **Read** `.claude/skills/upgrade-microbus/SKILL.md` (the new content) and follow it from Step 1, which a continued chain skips, **carrying the same `TARGET` forward** - if the user supplied a specific `TARGET`, it stays the `TARGET` for `NEXT` and every later hop; only an unspecified `TARGET` defaults to "latest". Do not continue from this in-context copy, or from the `migration.md` read earlier, because `NEXT`'s `SOURCE`/`DEST` and migration are what must run next. `CURRENT` is now `DEST`, which is `NEXT`'s `SOURCE`, so `NEXT`'s Phase 1 fires and advances one more increment. The chain ends at the hop that finds no `NEXT` in range.
