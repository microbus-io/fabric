# Installing the rules and skills

The handoff of an upgrade runs the copy of this program that the next release ships:
`go run github.com/microbus-io/fabric/cmd/installskills@NEXT`. A release that is out cannot be fixed, so the `SKILL.md`
of `upgrade-microbus` holds only that command, and each release decides here how its own rules and skills are laid out
and how the ones before them are recognized.

Every release from v1.53.0 on has that command in its `SKILL.md`, which sets three constraints:

- The path of this package and its use, with no arguments from the project's root, never change.
- The framework's `go.mod` has no `replace` or `exclude` directive, since `go run` refuses a package at a version whose
  module has one. `TestGoMod` checks it.
- The program imports only the standard library, so that running it downloads no other module's code.

The program finds the files to install next to its own source code, which `go run` compiles from the module cache, or
from a local copy of the framework that the project's `go.mod` names in a `replace` directive. They cannot be embedded,
because `go:embed` does not reach outside the package's directory. A build with `-trimpath` does not record where the
source code is, and is refused.

A framework skill is recognized by `author: microbus.io` in the front matter of its `SKILL.md`, not by its name or by a
list, so that a skill a release no longer ships is deleted too. A folder without that line is the project's own, unless
it is empty, as an interrupted install can leave it. `TestSkills` checks that every skill carries the line.
