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

`errors.New` no longer includes the message of an error that it is given as an argument of its own (1). Then tell the user
what else changed (2).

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

### 2. Tell the User

The `errors` module v1.4.0 encodes errors as JSON differently in a few cases, which a client that reads the JSON of an error
may notice. A property that has the name of a field of the error, which is `error`, `statusCode`, `faultCode`, `severity`,
`stack` or `trace`, is written as `!BADKEY_<name>`, such as `!BADKEY_statusCode`, where it was dropped. A property that JSON
cannot hold, such as a `NaN`, is written as `!BADVALUE_<name>`, with its type and the reason, where Microbus left it out. A
property that is an error is written as its message. The names of the fields match exactly, case included, so a
`StatusCode` is a property, and not the status code.

If a type of the project embeds `*errors.TracedError` and has a `MarshalJSON` of its own, it has to have a `MarshalJSONTo` too,
or its own is ignored. Look for such types, and tell the user of any.
