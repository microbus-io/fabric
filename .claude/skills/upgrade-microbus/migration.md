# Release Migration

*This release's part of the `upgrade-microbus` skill, read by `SKILL.md` next to it.*

## Release Constants

- **`SOURCE`** = the version this release upgrades **from** (the previous release), e.g. `v1.44.0`.
- **`DEST`** = this release's own version, e.g. `v1.45.0`.

```
SOURCE = v1.55.0
DEST   = v1.56.0
```

## Migration (v1.55.0 -> v1.56.0)

*Phase 1 of `SKILL.md` applies this after it pins `go.mod` to `DEST`, and then regenerates the boilerplate and runs
`go vet` itself.*

The fields of Out structs are in the reply also when they are zero, other than a nil pointer (1), which code that reads replies as JSON can
notice (2). The `Temperature` of an LLM call is a pointer (3). The `dv8` module is stricter about its tags, and treats
pointers differently (4). Then tell the user what else changed (5).

### 1. Take `omitzero` Off the Out Structs (Scripted)

`genservice` refuses `omitzero` and `omitempty` in the `json` tag of a field of an Out struct, unless the field is a pointer,
which must have `omitzero`. Run this from the root of the project. It corrects the tags of the Out struct of every
function, event, task and workflow, and of no other struct:

```bash
find . \( -path ./vendor -o -path ./.claude \) -prune -o -name definition.go -path '*api/definition.go' -print \
  | while read -r def; do
      dir=$(dirname "$def")
      outs=$(cat "$dir"/*.go | perl -0777 -ne 'print join "|", /\bOut:\s*(\w+)\{\}/g')
      if [ -n "$outs" ]; then
        OUTS="$outs" perl -i -pe \
          'if (/^type ($ENV{OUTS}) struct \{/ .. /^\}/) {
             if (/^\s*\w+(,\s*\w+)*\s+\*/) { s/(json:"[^"]*?),omitempty\b/$1,omitzero/ }
             else { s/(json:"[^"]*?),omit(zero|empty)\b/$1/ }
           }' "$dir"/*.go
        gofmt -w "$dir"
      fi
    done
```

If `genservice` still names a field, such as one of a struct that is declared in a `type ( ... )` group, correct its tag by
hand, as the error says.

### 2. Check the Code That Reads Replies as JSON (Grep-Guided)

A generated client reads the replies as before. Code that reads the JSON itself now finds every field of the Out struct that is not a nil pointer: a
0, a `false`, an empty string, `[]` for a nil slice, `{}` for a nil map, `null` for a nil `any`, and `0001-01-01T00:00:00Z`
for a zero `time.Time`. Where a time can be missing from a reply, make the field a `*time.Time` with `omitzero`, so that it is
left out. Ask the user before you change the type of a field.

- **Tests that compare the JSON of a reply:** `go vet` does not find them. The tests at the end of the upgrade do.
- **Pages and scripts that check whether a field is there:** look at those that call the microservices, for a check such as
  `reply.items === undefined`, `'items' in reply` or `reply.items ? ... : ...`. An empty list is true in JavaScript.

  ```bash
  grep -rnE --include='*.js' --include='*.ts' --include='*.html' --exclude-dir=vendor --exclude-dir=node_modules --exclude-dir=.claude \
    'fetch\(|WebSocket\(' .
  ```

### 3. Make `Temperature` a Pointer (Grep-Guided)

`Temperature` of `llmapi.ChatOptions` and `llmapi.TurnOptions` is a `*float64`, so that a temperature of 0 reaches the
provider.

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\bTemperature\b' .
```

- `Temperature: 0.5` becomes `Temperature: new(0.5)`, and a variable `t` becomes `new(t)`.
- Where a 0 meant the default of the provider, such as in a config, set the field only if the value is not 0. If the code does
  not tell whether a 0 was meant as a temperature, ask the user.
- Code that reads the field checks it for `nil` first.

### 4. Check the `dv8` Tags (Grep-Guided)

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'dv8:"' .
```

**On a pointer to a string, a number, a bool, a `time.Time` or a `time.Duration`:**

- `default` replaces only `nil`, where it also replaced a zero that was given.
- `notzero` refuses a pointer to a zero as well as `nil`. Use `notnil` if a zero is accepted.
- `val` constraints apply to a zero that was given, such as a 0 with `val>=5`.

**On other fields:**

- `notzero` on an array of a fixed size, or on an `any`, is now enforced.
- `NaN` fails every `val` constraint other than `!=`.
- `tolower` and `toupper` also change a `default`: `tolower,default=US` gives `us`.

**Tags that are now refused,** which keeps the microservice from starting. Replace each with a `Validate` method, or do the
work in the handler:

- `key trim`, `key tolower`, `key toupper` and `key default=`, since a key of a map is not changed
- More than one `on` in a tag or more than one `delegate` in a struct, and an `on` after `each` or `key`
- `len` on an `any`
- A `default` that does not fit the type of the field, such as `default=300` on an `int8`

### 5. Tell the User

Tell the user, as far as it applies to the project:

- The OpenAPI documents list the fields of the replies as required, other than pointers. A `notzero` list or map is no longer described as having
  at least one element, since `dv8` accepts an empty one. Use `len>0` for one that must not be empty.
- Clients outside the application get the fields that were missing from the replies when they were zero. One that refuses a
  field that it does not know needs a change.
- `gencreds` no longer takes a call for one of a microservice because the code is in its directory. If a helper there keeps
  the microservice in a field or a variable whose type is an interface, its calls get a warning and no permission, so they
  would fail in production. Run
  `go run github.com/microbus-io/fabric/cmd/gencreds --bundle main/main.go --check`, and resolve the warnings as
  `.claude/rules/acl.txt` describes.
