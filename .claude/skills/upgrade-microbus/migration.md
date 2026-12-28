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
expressions, such as `requiredClaims`, check for an element of a list with `->` (2). Microbus reads and writes JSON with
`encoding/json/v2`, which is stricter (3), and so does Dwarf, whose durations in state change their unit (4). Then tell
the user what else changed (5).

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

A test that expects the message of such an error fails when the upgrade runs the tests at its end: correct the message
that it expects then.

### 2. Update the Boolean Expressions (Grep-Guided)

The `boolexp` module v1.5.0 evaluates the expressions of `requiredClaims`, `IfActor` and the `when` of a transition of a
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
- **A number of 2^53 or more is an error,** since a `float64`, which every number of an expression is, may round it.
  Write such an ID as a string, as in `uid=='7300000000000000001'`, and carry it as a string in the claims or the state.

### 3. Check the Types That Cross the Bus (Grep-Guided)

Microbus reads and writes JSON with `encoding/json/v2`: the generated code, the bodies, query arguments and replies of
endpoints, the configs, the distributed caches, the claims of actors and the results of Python workers. Code of the
project that imports
`encoding/json` itself keeps working, and can move later. Check the types of the api packages, and those that the project
passes to `svc.Request`, caches or configs, for what v2 reads and writes differently. A mismatch is mostly not an error:
a field is left unfilled, or a value is written that was left out.

- **Names match exactly, case included.** A field without a `json` tag has its Go name, and a client that writes it
  otherwise, such as `name` for `Name`, no longer fills it. Find the fields without a tag:

  ```bash
  grep -rnE --include='*.go' --exclude=client.go '^\s+[A-Z]\w*(\s*,\s*[A-Z]\w*)*\s+[][*.A-Za-z0-9_]+\s*(//.*)?$' \
    $(find . -type d -name '*api' -not -path './vendor/*' -not -path './.claude/*')
  ```

  Then find the types outside the api packages that JSON fills: the claims that the project reads with
  `frame.ParseActor`, and the values that it stores in a distributed cache. Follow each call to the type that it reads
  into:

  ```bash
  grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'ParseActor\(|NewDistribCache\(' .
  ```

  Leave the fields of a type that is not JSON, such as one that only Go code uses. Give each other a camelCase `json`
  tag with `omitzero`, as the `add-type` skill does. An untagged field of a claims struct, such as `Roles`, would no
  longer be filled, and a handler that checks it would let the actor do less or more than before. Where external
  clients use a field, ask the user which name they send and read, and add `case:ignore` for clients that write it
  otherwise: `json:"name,omitzero,case:ignore"`.
- **`omitempty` leaves out only an empty string, list or object, and a null.** A zero number, a `false` and a zero
  `time.Time` are written. Change `omitempty` to `omitzero`, on these at least:

  ```bash
  grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'json:"[^"]*,omitempty' .
  ```

- **`,string` on a field of type `string` or `bool` fails** to encode and to decode. It still works on a number. Remove
  it from a `string`. On a `bool`, ask the user whether clients send the value in quotes, as `"true"`: if they do, give
  the field a type of its own with `MarshalText` and `UnmarshalText`, which is written in quotes. If not, remove it:

  ```bash
  grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'json:"[^"]*,string' .
  ```

- **The errors of decoding are those of v2.** Code that looks for a `*json.UnmarshalTypeError` or a `*json.SyntaxError` in
  an error of Microbus no longer finds it. Go by the status of the error, which is a `400`:

  ```bash
  grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'UnmarshalTypeError|json\.SyntaxError' .
  ```

- **A nil list or map is written as `[]` or `{}`,** where it was `null`, in every reply and in every call of a page over a
  WebSocket. Look in the project's pages and scripts for tests of `null` on what an endpoint returns, and have them take
  an empty list or object too:

  ```bash
  grep -rnE --include='*.html' --include='*.js' --include='*.ts' --exclude-dir=node_modules --exclude-dir=.claude \
    '[!=]==? *null|null *[!=]==?' .
  ```

- **JSON that names a member twice is refused** with a `400`, where the last one won, **anything after the value of a
  body is refused**, and **a `null` sets a number or a bool to zero**, in a body and in a query argument, where it left the
  value as it was. Tell the user, for clients that send such JSON.
- **Text that is not valid UTF-8 is refused**, with a `400` in a body, a query or a path argument, and with an error that
  names the field in what a microservice writes, where each bad byte was replaced with U+FFFD. Look for `string` fields
  that hold binary data, such as a hash or the bytes of a file, and make them `[]byte`, which is written in base64.
- **A number that passes through an untyped value is exact only up to 2^53,** as it was with `encoding/json`, such as
  in an `any`, a `map[string]any`, the claims of an actor or a workflow's state read into an `any`. A field of an integer
  type is exact at any size. `pub.Actor` now refuses claims with a number of 2^53 or more, as `Mint` does. Look for IDs
  that can be larger, such as Snowflake IDs, where they pass through such values, and tell the user of any, to carry them
  as strings.
- **A `[N]byte` is base64,** where it was a list of numbers, and neither version reads what the other writes. Tell the
  user of any such field in a type that crosses the bus, since replicas of the old and the new version cannot exchange
  it. A `[]byte` is base64 in both.

- **WebSocket labels are lists of strings.** `SocketLabels` and `SocketSelector` are `map[string][]string`, and
  `httpingressapi.Select` takes names and values as strings, in pairs, where a name given more than once takes any of its
  values. The compiler finds the calls. Write a single value in braces, `SocketLabels{"room": {room}}`, a number as text
  with `strconv`, and a slice of values in `Select` as one pair for each. Read a label as `labels["room"]`, where it was
  `labels.Values("room")`. A `sub` claim that is not a string counts as none for a connection, which is then protected by
  its address alone: if the project issues `sub` as a number, tell the user to issue it as a string.
- **Raw JSON is a `jsontext.Value`** of `encoding/json/jsontext`, where it was a `json.RawMessage`: the schemas and the
  arguments of `llmapi.Tool` and `llmapi.ToolCall`, and what `llmapi.ToolArguments` returns. The compiler finds the uses.

Code that writes JSON for the bus by hand, such as a web handler that returns JSON, can call `httpx.MarshalPayload` and
`httpx.UnmarshalPayload`, which write a `time.Duration` as nanoseconds and the keys of maps in a fixed order, as the
generated code does. With `encoding/json/v2` alone, a `time.Duration` fails to encode.

When the upgrade runs the tests at its end, a test struct without tags fails the same way, as does a test that compares
the JSON of a map with its keys in order: encode it with `json.Deterministic(true)`.

### 4. Update the Workflows (Grep-Guided)

Skip this step if the project has no workflows. Dwarf v0.23.0 moves to `encoding/json/v2` too, with the changes of step 3
for what a task writes to state, and these:

- **A duration in state is nanoseconds.** `SetDuration` and `GetDuration` stored milliseconds, and now store nanoseconds,
  as `Set` of a `time.Duration` did already. Change each `when` that compares a duration written with `SetDuration` from
  milliseconds to nanoseconds, and each client that reads one:

  ```bash
  grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'SetDuration|GetDuration' .
  ```

- **A nil list or map sets the field to `[]` or `{}`,** and no longer deletes it, also when a task returns it as an
  output. Look at the tasks that return a nil slice or map, or call `flow.Set` with one, to delete a field, and have them
  call `flow.Del` instead. A `when` that tests `items != nil` is true for an empty list now: use `len(items) > 0` where
  it means that there are items.
- **`GetJSON` and `SetJSON` of the state take a `jsontext.Value`,** where they took a `json.RawMessage`, and
  `Reducer.Reduce` is gone. The compiler finds the uses.
- **Text that is not valid UTF-8 fails `flow.Set`,** with an error that names the field, where its bytes were replaced.
  Check that the tasks do not ignore the error of `flow.Set`, and store binary data as a `[]byte`.
- **A number in the state is a `float64` to a `when` and to a reducer,** exact only up to 2^53. A `when` with a number of
  2^53 or more is refused when the graph is validated: quote such an ID, as in `orderID=='1234567890123456789'`, and
  have the tasks hold it as a string. `add` rounds a larger sum, and `union` takes two large IDs that round alike for
  one. A `when` that compares a duration of more than about 104 days, which passes 2^53 nanoseconds, compares it in
  seconds or milliseconds instead, from a field that holds them.

### 5. Pin `modernc.org/libc`

If `go.mod` requires `modernc.org/libc` at a version above v1.80.1, the version that `modernc.org/sqlite` v1.64.0 is built
against, pin it back, since upgrading Microbus does not lower it:

```bash
go get modernc.org/libc@v1.80.1
```

### 6. Tell the User

The `errors` module v1.4.0 encodes errors as JSON differently in a few cases, which a client that reads the JSON of an error
may notice. A property that has the name of a field of the error, which is `error`, `statusCode`, `faultCode`, `severity`,
`stack` or `trace`, is written as `!BADKEY_<name>`, such as `!BADKEY_statusCode`, where it was dropped. A property that JSON
cannot hold, such as a `NaN`, is written as `!BADVALUE_<name>`, with its type and the reason, where Microbus left it out. A
property that is an error is written as its message. The names of the fields match exactly, case included, so a
`StatusCode` is a property, and not the status code.

If a type of the project embeds `*errors.TracedError` and has a `MarshalJSON` of its own, it has to have a `MarshalJSONTo` too,
or its own is ignored. Look for such types, and tell the user of any.

Tell the user to rebuild and redeploy every microservice of the application, and to stop every replica of the old
version, the task servers included, before starting the new ones. Replicas of the two versions do not work together on
one bus: they write JSON differently, and configurators can each keep their own repository. If the project has
workflows, tell the user too that a flow that holds a duration written with `SetDuration` reads it a million times
shorter once it is upgraded, so to let such flows finish first, and not to `Continue` or `Fork` one that finished.
The same goes for flows whose graph has a `when` with a number of 2^53 or more, whose steps fail once upgraded.

Tell the user that `time.Duration` is still an integer of nanoseconds on the bus, which the OpenAPI documents now say.
A client that should send a duration as text, such as `1m30s`, needs a type of its own with `MarshalText` and
`UnmarshalText`, which changes the wire format of the field.
