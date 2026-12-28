# Release Migration

*This release's part of the `upgrade-microbus` skill, read by `SKILL.md` next to it.*

## Release Constants

- **`SOURCE`** = the version this release upgrades **from** (the previous release), e.g. `v1.44.0`.
- **`DEST`** = this release's own version, e.g. `v1.45.0`.

```
SOURCE = v1.53.0
DEST   = v1.54.0
```

## Migration (v1.53.0 -> v1.54.0)

*Phase 1 of `SKILL.md` applies this after it pins `go.mod` to `DEST`, and then regenerates the boilerplate and runs
`go vet` itself.*

`errors.New` no longer includes the message of an error that it is given as an argument of its own (1). Boolean
expressions, such as `requiredClaims`, check for an element of a list with `->` (2). Then tell the user what else changed
(3).

### 1. Include the Cause in the Message of an Error (Grep-Guided)

The `errors` module v1.4.0 changes what `errors.New` does with an error that is not consumed by a verb of its pattern, as in
`errors.New("failed to open file", err)`. It still wraps it, so `errors.Is` and `errors.As` find it, and the new error
inherits its status code, fault code and properties. But the message of the new error no longer includes it: it says
`failed to open file`, where it said `failed to open file: no such file or directory`. `%w` in the pattern includes it. The
code compiles as it is, and only a test that checks a message fails. Find the calls:

```bash
find . -name '*.go' -not -path './vendor/*' -not -path './.claude/*' -print0 | xargs -0 perl -0ne '
  while (/\berrors\.New(\((?:[^()"`]++|"(?:[^"\\]|\\.)*+"|`[^`]*+`|(?1))*\))/g) {
    my ($call, $pos) = ($1, $-[0]);
    my $literal = $call =~ /^\(\s*["`]/;
    next if $literal && $call =~ /^\(\s*"(?:[^"\\]|\\.)*%w/;
    next if $literal && $call !~ /,\s*(?:\w+(?:\(\))?\.)*(?!Error\b)(?:[eE]rr\w*|\w*Err|[cC]ause|\w*Cause|Canceled|DeadlineExceeded)(?:\(\))?\s*[,)]|\.\.\.\s*\)$/;
    my $line = 1 + (substr($_, 0, $pos) =~ tr/\n//);
    (my $one = $call) =~ s/\s+/ /g;
    print "$ARGV:$line: errors.New$one\n";
  }'
```

The search finds an error by its name, such as `err`, `fetchErr`, `ErrNotFound`, `cause` or `ctx.Err()`. Look also at
functions of the project that make its errors, and at errors whose names it does not know. At each call:

- Where the cause belongs in the message, which is almost everywhere, add `: %w` to the pattern, and move the error to its
  place among the arguments of the pattern: `errors.New("reading '%s'", name, err)` becomes
  `errors.New("reading '%s': %w", name, err)`.
- An empty pattern with a status code before the error, as in `errors.New("", http.StatusUnauthorized, err)`, now says only
  `unauthorized`. Write `errors.New("unauthorized: %w", err, http.StatusUnauthorized)`.
- Where the errors are in a list passed as `args...`, take them out of it, and give them to a `%w`, joined with
  `errors.Join` if there are several.
- Leave a call whose pattern prints the error with another verb, such as `%v`, and one whose message says it all already,
  such as `cancelled` with `context.Canceled`.
- Leave out a cause that an external client should not see in the message of a `4xx`, as `.claude/rules/microbus.md` says.
  Show the user any that you leave out for that reason.
- A pattern that is not a string literal, such as a message from a remote API, is read as a format, so a `%` in it takes
  the place of an argument. Make the message the argument of a `"%s"`: `errors.New("%s", message, http.StatusBadGateway)`.

Run the tests of the packages that changed, and correct the messages that they expect.

### 2. Update the Boolean Expressions (Grep-Guided)

The `boolexp` module v1.4.0 evaluates the expressions of `requiredClaims`, `IfActor` and the `when` of a transition of a
workflow. It adds `->`, which checks whether a list contains a value, as in `roles->'admin'`, `['any key']` for a key that
is not a name of letters, digits and underscores, `[0]` for an element of a list, `len(x)` and the constant `nil`. Most
expressions that it no longer takes fail to parse, so the microservice fails to start, and `genservice` refuses one in
`RequiredClaims` when Phase 1 regenerates the boilerplate. A few change their result without an error. Find the
expressions:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude \
  'RequiredClaims|IfActor\(|AddTransition(When|Switch)\(|boolexp\.(Eval|Parse|Validate)\(' .
```

Look also for expressions that the project builds at run time, or reads from a config or a database. In each:

- **Check for an element of a list with `->`.** `roles.admin` still means `roles->'admin'` where `roles` is a list, but the
  dot is the older notation, which a later version removes. It matches an element by its text, so `ids.5` is true for `5`
  and `"5"`, and it cannot name an element such as `read:orders`. Rewrite each `list.value` as `list->'value'`, with the
  value quoted, and a negated `!roles.admin` as `!(roles->'admin')`. Leave a dot that reads a property of a nested object,
  such as `address.country`: ask the user where the claims or the state do not tell which it is.
- **A key that holds a dot is written `['a.b']`.** `a.b` reads `b` in the object `a`, and no longer the key `a.b` at the
  top. A claim named by a URL, such as `https://example.com/roles`, is written `['https://example.com/roles']`.
- **An empty list or object is false on its own.** A bare `roles` was true for `"roles": []`, and is false now, like an
  absent claim. Check that a condition such as `roles` or `!items` still means what it should.
- **`nil` is a constant.** `x==nil` and `x!=nil` compared `x` with a symbol named `nil`, which was absent unless a claim or
  a field had that name, so they mostly keep their result. A nil slice or map in a struct that is evaluated is now an empty
  list or object, and not `nil`, so `x!=nil` is true for it.

Run the tests of the packages whose expressions changed.

### 3. Tell the User

The `errors` module v1.4.0 encodes errors as JSON differently in a few cases, which a client that reads the JSON of an error
may notice. A property that has the name of a field of the error, which is `error`, `statusCode`, `faultCode`, `severity`,
`stack` or `trace`, is written as `!BADKEY_<name>`, such as `!BADKEY_statusCode`, where it was dropped. A property that JSON
cannot hold, such as a `NaN`, is written as `!BADVALUE_<name>`, with its type and the reason, where Microbus left it out. A
property that is an error is written as its message. The names of the fields match exactly, case included, so a
`StatusCode` is a property, and not the status code.

If a type of the project embeds `*errors.TracedError` and has a `MarshalJSON` of its own, it has to have a `MarshalJSONTo` too,
or its own is ignored. Look for such types, and tell the user of any.
