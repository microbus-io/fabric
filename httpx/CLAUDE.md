## Design Rationale

### `ValidateHostname` is identity-strict, single-purpose, and not lenient

`httpx.ValidateHostname` is the single source of truth for what a canonical Microbus identity hostname looks like:
lowercase letters, digits, dots, and hyphens only (`^[a-z0-9-]+(\.[a-z0-9-]+)*$`), length at most 252, no leading or
trailing dot, no consecutive dots, no `id-`, `loc-` or `ext-` first segment, not equal to `all` or `null`, no `.all`
suffix. Callers are responsible for normalization - the validator does not trim or lowercase, and errors on
non-canonical input.

All but one of the strict rules exist to keep the wire format unambiguous:

- **No underscore.** `_` stands for `.` inside NATS subject segments (see `connector/CLAUDE.md`, "Hostname encoding"),
  and separates the hostname from the rest of the name of a credentials file (`internal/transport/CLAUDE.md`). A
  hostname without it reads the same in all of them.
- **No `id-`, `loc-` or `ext-` first segment.** `id-` and `loc-` are reserved for the per-instance and locality
  slots in the NATS subject layout, and `ext-` for segments that carry data to the handler and that routing drops.
  The publisher reads these prefixes only before the hostname, so a hostname starting with one would collide with it,
  while a later segment may use them.
- **No `all` or `*.all`.** `all` is the broadcast hostname used by the control plane; `<id>.all` is how broadcast
  addressing routes to a specific instance.
- **No `null`.** This one is for config files, where YAML reads such a key as null (see `cfg/CLAUDE.md`).
- **Lowercase only.** Keeps the canonical identity form unambiguous. The framework already lowercases hostnames in
  subject construction, so accepting mixed case at registration time would just delay the normalization to a
  less-obvious place.

`ValidateHostname` is intentionally narrow. It does not have variants for "loose" or "route" hostnames, and `httpx`
exposes no other hostname helpers - the package owns the *what* of a valid Microbus identity and nothing more.
Higher-level packages (notably `sub` for subscription route hostnames) sometimes need to accept a slightly looser shape;
they handle that with their own preprocessing on top of this validator.

The HTTP ingress applies a looser check of its own to the internal hostname in the path of an external URL, which admits
underscores (`coreservices/httpingress/CLAUDE.md`). The external
`Host` is another matter, which the ingress checks against its `AllowedHosts` config.

### Three magic field names drive reflection-based payload routing

`HTTPRequestBody`, `HTTPResponseBody`, and `HTTPStatusCode` are recognized by `ReadInputPayload` / `WriteInputPayload` /
`ReadOutputPayload` / `WriteOutputPayload` via `reflect.FieldByName` lookup. They are not types or interfaces - they are
well-known *string* names that the reflection layer matches against:

- **`HTTPRequestBody`** on an input struct reroutes body parsing into that field instead of the parent struct, and on
  the outbound side reroutes only that field into the body (other fields go into the query string).
  The client sends it as JSON whatever its type, a `string` or `[]byte` included: the receiver decodes it as JSON, and
  ignores the `text/plain` that `SetRequestBody` would label raw bytes with. Only its `json:"-"` tag keeps it out of the
  query, which `genservice` requires.
- **`HTTPResponseBody`** on an output struct reroutes response-body decoding into that field instead of the parent.
- **`HTTPStatusCode`** on an output struct receives the response status code (read side) or sets the response status
  code (write side) via `Int` semantics, so the field type must be a signed integer; any other type is an error on
  either side.

The string-name convention exists because Go does not allow struct tags on *function arguments*, and the framework's
typed-endpoint signatures are function arguments - there is no syntactic surface to attach a `microbus:"body"` tag to.
The magic names are the only available channel for expressing this contract in pure Go signatures. Renaming any of these
fields silently disables the magic; there is no compile-time check.

### `MarshalPayload` and `UnmarshalPayload` are the JSON of the bus

The two functions are the one place that says how Microbus writes and reads JSON: `encoding/json/v2`, with a
`time.Duration` as an integer of nanoseconds, since v2 has no default for it, and the keys of maps in a fixed order.
`httpx` uses the same options for bodies, query arguments and deep objects, the generated code reads and writes JSON
only through these functions and `pub.Body`, and downstream code that writes such a body by hand, as a web handler
does, calls them too. JSON in a format of its own is not a payload, and does not take them: the requests to a remote
API, the JSON-RPC of the MCP portal, or a value shown on a page. Do not export the options instead: a variable of options
can be changed by any package, and a list of them would have every caller repeat it. `frame` and `internal/utils`, which `httpx` imports, cannot call them, and spell the duration option out.

The godoc promises JSON, rather than an encoding of the framework's that could change. The bus's format is public
already: external clients, pages and replicas of older versions send JSON to functional endpoints, and JWT claims,
config values and Dwarf's carriers are JSON whatever `httpx` writes. Another encoding would be a breaking change, and
would need content negotiation, whatever the godoc said.

`MarshalPayload` encodes whole before it writes, since `json.MarshalWrite` can leave part of the output behind when it
fails, and a response with half a body is worse than an error. `UnmarshalPayload` reads to the end, and refuses anything
after the value, as a body holds one.

### Input payload precedence: body < query < path

`ReadInputPayload` populates the input struct in this order:

1. Body via `ParseRequestBody` (JSON or form).
2. Query string via `DecodeDeepObject` (overwriting the body where they collide).
3. Path arguments via `DecodeDeepObject` (overwriting both).

Last write wins. The path names the resource that the request is for, in logs, traces and NATS ACLs, so a `PUT` to
`/items/A` whose body names `B` acts on `A`.

An empty path argument is not given rather than empty, and leaves what the body set. The generated clients depend on
it: they send the arguments of a method with a body in the body alone, and request `/items/`. Do not refuse an empty
one, nor have the clients fill the path from the input: a value with a slash, or a long one, works in the body and is
refused in a path. A bare `null` in the path likewise leaves what the body set where the type cannot be nil, such as a
number, as it does in the query.

A form in the body is read whatever the method, as JSON is, since a `DELETE` whose arguments are silently ignored would
act on their zero values. `http.Request.ParseForm` reads that of a `POST`, `PUT` or `PATCH` only (`parseFormBody`).

The query overrides the body one path at a time. Each argument sets only the value it names, so `m[k][y]=2` changes
`y` in the body's `m["k"]` and keeps its other fields, and `tags[1]=b` replaces one element of the body's slice.

### `BodyReader` is the framework's reusable-buffered body

`BodyReader` wraps a `[]byte` as both an `io.Reader` and `io.Closer`, plus exposes `Bytes()` and `Reset()`. It exists
because the framework needs to:

1. **Read the body more than once.** The connector's request handler may parse headers, dispatch, and re-parse the body
   during defragmentation. `Reset()` rewinds without reallocating.
2. **Hand the underlying bytes to optimization paths.** `Copy` and `NewFragRequest` both type-assert
   `Body.(*BodyReader)` and operate on the raw byte slice when possible.

`Close()` is a no-op - there's nothing to close, but the type satisfies `io.ReadCloser` for `http.Request.Body` /
`http.Response.Body`. The connector substitutes `BodyReader` into incoming requests when it has a buffered body to give
them. Handlers should not depend on it: the body of a request that arrived in fragments reads from one fragment after
the other and cannot be rewound, and a request without a body may carry `http.NoBody`.

The bytes behind `Bytes()` are shared, and read-only by contract. The short-circuit transport hands a single
in-process recipient the sender's own `*http.Request`, so its `BodyReader` wraps the caller's bytes, which
`pub.Body` takes without copying. When several in-process handlers match, the request is serialized once and every
recipient's `BodyReader` wraps the same buffer. Sharing spares in-process delivery a copy of the body per
recipient. Framework code reads them and never writes them, and the usual ways of reading a body
(`io.ReadAll`, `ReadInputPayload`, a JSON decoder) copy whatever they keep. `Copy` is the one exception, adopting a
response's bytes under an explicit ownership transfer. `TestConnector_FanOutSharesBodyBytes` decodes one fanned-out
request in two recipients under `-race`, which flags a write in place anywhere on the receive path.

### `ReadRequest` splits headers from body to hand back a `BodyReader`

`ReadRequest([]byte)` is the connector's inbound-request parser. It runs the standard `http.ReadRequest` over the
buffer to parse the header section, then sets `req.Body` to a `BodyReader` over the rest of the same buffer,
starting exactly where the parser stopped reading.

The point is *not* to avoid a body copy. `http.ReadRequest` does not copy the body either - it leaves `req.Body`
as a reader over the buffered source, and `bufio` bypasses its own buffer for a large read, so raw read
throughput is already fine. The point is the *type*: a body parsed by `http.ReadRequest` is an opaque
`http.body`, so the `BodyReader` fast paths never engage. By handing back a `*BodyReader` instead, `ReadRequest`
makes the inbound body (1) re-readable via `Reset()` - the connector re-reads it during defragmentation and the
handler may read it more than once - and (2) eligible for the zero-copy paths in `Copy` (ownership transfer into
a `ResponseRecorder`) and `NewFragRequest` (skip the fragment-array allocation). Those matter on a forwarding,
re-serializing, or re-fragmenting path, not on a terminal handler that decodes the body once. It also gives the
connector an exact body length (`Bytes()`) without re-measuring.

This is the substitution the `BodyReader` note above refers to when it says "the connector substitutes
`BodyReader` into incoming requests."

The body boundary is taken from the parser itself (the bytes the `bufio.Reader` consumed for the header), not from a
separate search for `\r\n\r\n`. The standard parser also accepts bare `\n` line endings, so a separate search could
disagree with it about where the header ends, and a fallback to the standard parse wherever the search failed would skip
the checks. With one boundary, every request goes through the same checks before the connector acks and dispatches it.

Because the body is the tail of the buffer rather than the declared number of bytes, the parser checks the
declared `Content-Length` against the tail and rejects a mismatch with a 400. Without the check, a sender could
declare one length and deliver another, and a handler that trusts `ContentLength` for a size limit or a buffer
would act on the declared value. `DefragRequest` relies on it: each fragment's length is already verified, so the
reassembled length is a sum of verified values.

A chunked body is decoded and handed back as a `BodyReader` with an exact length and header, so handlers and
reassembly see the same shape either way. Bytes after the last chunk are rejected with a 400, the chunked
counterpart of a length mismatch. `net/http` writes a non-nil body with a zero `ContentLength` chunked, and senders on
earlier releases sent an empty body that way, as a lone `0\r\n\r\n`, so decoding rather than rejecting chunked
framing keeps their requests readable. Request trailers are rejected: nothing in the framework can publish them, and
normalizing the framing to Content-Length would drop them when the request is forwarded.

### `Result` keeps a length declared without a body, and the absence of one

A handler of `HEAD` sets `Content-Length` to the length a `GET` would return and writes no body, so `Result` keeps the
`Content-Length` a handler set when it wrote no body, and sets it to the length of the body otherwise. A response
without a body that declares no length, or one that is not a valid number, gets none, rather than 0: a length can be
unknown without a body, such as that of a `GET` that the ingress's `Compress` would compress, and 0 would claim an
empty one. The `ContentLength` field is always the length of the body, so code that sizes a buffer from it cannot be
made to allocate for a body that is not there, and `http.Response.Write` does not fail on a length the body does not
have. `Result` does not know the request's method: the HTTP ingress, which does, removes a declared length from a
bodiless response to any other method, since `net/http` would otherwise end the response without its body, and the
client would get an unexpected end of the response.

A status that has no body (1xx, 204 and 304) gets none from `Result`, whatever the handler wrote. A functional endpoint
that returns 204 writes the JSON of its other outputs, and without the drop the short-circuit transport would hand that
body to the caller while NATS, read as `net/http` reads it, would not. A 1xx or 204 also loses its `Content-Length`,
which RFC 9110 forbids there, and a 304 keeps a declared one, the length of the resource.

The bus carries one response per request, so `WriteHeader` ignores an interim status, as 103 Early Hints. `net/http`
sends it ahead of the final response, whose status is still 200 unless set. Recorded as the final status, it would drop
the body that the handler writes next. 101 Switching Protocols is the exception, since `net/http` takes it as final.

### `WriteResponse` and `ReadResponse` carry a declared length across NATS

`http.Response.Write` leaves out the `Content-Length` header and frames the message by the `ContentLength` field. For
a bodiless response, it writes `Content-Length: 0` where the status allows a body and none where it does not, so
neither a declared length nor its absence would survive. `WriteResponse` therefore writes the head of a bodiless
response itself: the status line, the headers, and `Content-Length` exactly as declared, or none. A response with a
body is written by `http.Response.Write`. Writing a bodiless response through `http.Response.Write` as a response to
`HEAD` was tried first: it took a made-up request to carry a declared length, an unknown length to leave it out, which
added `Connection: close`, and it still could not write a declared 0 on a 304.

`ReadResponse` parses like `ReadRequest`: the body is the rest of the buffer, in a `BodyReader`. A body must match its
declared length, which `http.ReadResponse` did not check until the body was read. A buffer that ends at the header is a
response without a body that keeps its declared length, or its absence, so the parser does not need the request's
method, which it does not know. A response without a `Content-Length` is framed by the end of the buffer, which
`http.ReadResponse` takes for a closing connection. `ReadResponse` always clears `Close`: it describes a connection,
and a response on the bus has none. A response whose status has no body is read without one, as `net/http` reads it,
should a sender other than `Result` write one.

### `Copy` transfers byte ownership when possible

When both the source `*http.Response.Body` is a `BodyReader` and the destination `http.ResponseWriter` is a
`*ResponseRecorder` (and the recorder is empty), `Copy` constructs the recorder's buffer *directly over the BodyReader's
unread bytes* - `bytes.NewBuffer(br.take())` - instead of copying. The comment in code calls this "somewhat risky: bytes
are now owned by the buffer." After this transfer, mutating either side affects the other. A write to the recorder is
not such a mutation: `take` clips the slice's capacity, so the write reallocates. Without the clip, two responses over
one cached page would each write their own ending into the page's spare capacity, one over the other.

The motivation was reducing memory churn on the request hot path - which on a busy ingress proxy or service mesh is the
biggest source of allocator pressure. If you call `Copy` and then mutate the source's body bytes downstream, expect
surprises.

The transfer takes only the bytes not yet read and moves the source's reader to the end, which is what the other
paths do: they stream from the read position with `io.Copy`. A caller that read part of a body before `Copy`
therefore gets the rest of it, whatever the body type and whatever the writer. Taking the whole buffer instead
would make the payload depend on the writer, and `Copy` cannot rewind a body that is not a `BodyReader`, so the
read position is the only rule that holds for every body. The framework's other `BodyReader` shortcuts
(`SetRequestBody`, `NewFragRequest`, `NewFragResponse`, and the connector's per-attempt request body) use the whole
buffer. The framework only hands them bodies nobody has read.

The same fast path adopts the source's header map when the recorder has no headers yet, and `ResponseRecorder.Result`
returns the recorder's own header map rather than a copy. Both are ownership transfers, not shared views: the contract
is that the source response is not used after `Copy`, and that `Result` is taken once, after the last write. Every
framework caller follows it - the ingress drops the bus response after copying it, each recorder-based middleware drops
its inner recorder after copying its result, and the connector discards its recorder once the response is sent. Cloning
instead was measured at about 1060ns, 10 allocations and 1200 bytes per `Copy` for a 12-key header, against 150ns, 5
allocations and 216 bytes for adopting the map, and a response pays that once per recorder layer it crosses. A violation
across goroutines shows up as a data race, so the race detector catches that kind. A violation within one goroutine does
not: editing the source response after `Copy`, or taking a second `Result` after more writes (which rewrites the first
result's `Content-Length` header while its `ContentLength` field keeps the old value), silently changes the other side,
so the godoc contract is the only protection there.

A nil source header map is not adopted, since a nil `Header()` would panic on the next write to it, including the one
`Result` makes to set `Content-Length`.

### `MultiResponseRecorder` is a type of its own

The connector gives a `MultiResponseRecorder` to every handler, since it cannot know which will answer through the
`Answerer`. It embeds a `ResponseRecorder`, which holds what a handler writes, rather than add the methods of the
`Answerer` to it: most recorders have no one to send an answer to, such as those of a middleware or a fragmentor. It
knows nothing of the bus, so that a test can give one to a handler and collect its answers.

`Copy` has to recognize both types, or a handler that copies a response to its writer loses the ownership transfer
above, with no error (`TestHttpx_CopyToMultiResponseRecorder`).

`Answer` takes no response, but sends what the handler wrote, so that an answer is written as an only response is. It
detaches the response by clearing the recorder, which gives the recorder another header map and another buffer, so
nothing is copied. The cost is that handlers that prepare answers in parallel need a lock to write and send them, as
they do for any `http.ResponseWriter`. Do not have it take a response to spare them the lock: every other handler would
have to build an `http.Response` by hand, and what is written to the writer would be ignored.

`Close` tells a handler that answered and left nothing from one that has a last answer to send, by `IsEmpty`. A recorder
keeps whether its status code was set, so that an empty 200 that a handler wrote is told from nothing. Do not take a
status code of 0 for one that was not set: a handler can write a 0 by mistake, which the HTTP ingress answers with a
500. The lock of the recorder keeps an answer from being numbered after the last reply, if a goroutine outlives the
handler.

### `DecodeDeepObject`: bracket and dot notation are interchangeable

`DecodeDeepObject(values, target)` accepts both `a[b][c]=v` and `a.b.c=v` for the same key path. The first step
normalizes either to segments (`normalizeDeepKey`), so callers do not need to pick one syntax. A dot inside brackets is
part of the name, so that a map can be keyed by a hostname or a file name. The segments are separated by the byte
`0xFF`, which no name can include, since a key that is not valid UTF-8 is refused before. `EncodeDeepObject` always
writes brackets. It refuses a name that has a bracket itself, and one with a dot at the top level, where no brackets are
around it, rather than write what would be read back as another name.

Because the two notations are aliases, two distinct keys can name the same field (`a[b]=1&a.b=2`), and a key can name
a field that another key nests into (`a=1&a[b]=2`). Either is rejected with a 400 that names the field, rather than
resolved by precedence. The keys come from a Go map, so any overwrite rule would depend on iteration order and decode
the same request differently from one call to the next, and a proxy or WAF in front may already have resolved the
duplicate its own way. Once sorted, a key sits next to its extensions, so comparing neighbors catches every colliding
pair. A repeated identical key (`a=1&a=2`) is not a conflict: `url.Values` holds its values in order and the last one
wins, unlike `url.Values.Get`, which returns the first. The check runs within one source, so the body < query < path
precedence of `ReadInputPayload` is unchanged.

Keys that differ only in case (`S=1&s=2`) are not conflicts either, though both reach the same struct field when it has
the `case:ignore` option. The later key in sort order wins, as the later member does in a JSON body with
the same two names. Map keys are case-sensitive, so only the target could tell the two cases apart, and the body
accepts them.

### `EncodeDeepObject` writes what `DecodeDeepObject` reads back

The generated clients send the arguments of a function in the query when its method has no body, and those beside an
`httpRequestBody`. `EncodeDeepObject` takes them from their JSON, so that a type's own marshaling applies, and walks its
tokens with `jsontext`, writing a number with the text it has: a `float64` holds integers exactly only up to 2^53, so a
64-bit ID decoded into one would arrive as another ID, with no error.

A list is written by index, the one form that also holds a list of structs. An element that has no arguments of its own,
such as a struct whose fields are all omitted as zero, is written as `{}` or `[]`, since the decoder refuses a list with
a gap. Not as `null`, which would give a list of pointers a nil element. Elsewhere, an empty list, map or struct is left
out, and a field that tells it from nil gets nil. A nil list or map is empty in JSON, so it is left out too, and a map
entry whose value is one loses its key. A nil pointer or interface is written as `null` wherever it is, since leaving it
out would lose the key of a map entry and the index of a list element. The texts `[]` and `{}` are written in double
quotes in a list, where they would be taken for these, and as they are elsewhere, since a v1.51 receiver would keep the
quotes.

### Sequential integer keys index a slice, and make an empty interface a slice

The target decides what a segment means: a struct field name, a map key, or a slice index. `m[0]=x` sets the key
`"0"` in a map, and `x[0]=a&x[1]=b` sets elements of a slice. A slice grows one element at a time, so a new index
must equal the slice's length: `x[1]=b` into an empty slice is a 400 rather than a slice with a zero element before
`b`. That also keeps `x[1000000]=b` from allocating a million elements. A fixed-size array ignores the indexes
beyond its length, as `encoding/json` does.

Only an empty interface has no type to decide by. It becomes a slice when the keys under it are exactly the indexes
`"0"`, `"1"`, ..., `"n-1"`, and a map otherwise, so `x[0]=a&x[1]=b&x[2]=c` decodes into `any` as `["a","b","c"]` and
`x[1]=b` alone as `{"1":"b"}`. An interface that already holds a map or a slice keeps it and is updated in place by the
arguments under it. An argument for the interface itself replaces what it holds: it is cleared first, since
`encoding/json/v2` decodes into the value that an interface holds by the type of that value, which would make `v=5` the
text `"5"` where the body had a text, and an error where it had an object.

### `DecodeDeepObject` sets each argument at its path

`DecodeDeepObject` sorts the normalized keys and walks the target with reflection, setting each argument at its own
path. It does not build a JSON document of the arguments: `encoding/json` rebuilds a map value or an interface it
decodes into, and decodes a slice to the document's length, so decoding the query as a document after the body would
lose what the body set beside each argument. `m[k][y]=2` would drop `m["k"].x`, and `tags[0]=A` would cut a slice of
three to one. The sort goes segment by segment, digits first by numeric value. It puts each key next to its
extensions for the conflict check, groups the keys under one map value or slice element so they are set together,
and lists slice indexes in order, which lets a slice grow one element at a time. An empty input returns at once,
because every functional endpoint decodes its path arguments and its query string even when both are empty.

The walk allocates nil pointers and creates nil maps on the way. Struct fields are matched as `encoding/json/v2` matches
the members of a body: by json tag or name, exactly, including fields promoted from embedded structs, those of a struct
field with the `embed` option, and embedded non-struct types, with the shallowest field winning. A field with the
`case:ignore` option also matches regardless of case, dashes and underscores. A field promoted through a struct embedded
twice at the same depth is ambiguous and is not set, and unknown fields are ignored, as is a field with the `embed`
option that is not a struct, which holds the members that no field names. Matching the body matters because the query
overrides the same struct the body filled, and a field that only one of them can reach would surprise. A map value is
not addressable, so the arguments under it are set in a copy that is stored back. A pointer held by an interface is
followed, so `val[zip]=94110` sets the field of the struct the pointer leads to.

A key of more than 64 segments is a 400. The walk recurses once or more per segment, and a goroutine that overflows its
stack ends the process, past any `recover`. Without a limit, a form of 900KB with one key nested into a `map[string]any`
does that, in one request from any client that can reach the endpoint. The limit is far below the 10,000 levels of
`encoding/json`, where a key into an `any` takes about 24MB of stack, because names are written by hand or from the
fields of a struct. A structure nested deeper than 64 levels goes in a JSON body, which the limit does not apply to.

A query value has no type of its own: `?x=42` may mean a number or the string `"42"`. The walk reaches the field the
value sets, so the field's type decides. A string, bool, integer or float that does not decode itself is parsed
directly: a string takes the value as it is, so a zip code needs no quoting, and a number, a bool or a `json.Number`
must follow JSON syntax, as it would in a body. Any other type, and a type with its own `UnmarshalJSON`, `UnmarshalText`
or `UnmarshalJSONFrom`, is decoded by `encoding/json/v2` from the value alone, as a JSON literal and then as a JSON string.
That covers `time.Time`, `[]byte`, `jsontext.Value`, an interface, and a custom ID type whose `UnmarshalJSON` takes
only a string. Apart from `null`, a query argument therefore means the same as the same field in the body.

`null` can be the word or the JSON null. In a type other than a string, it is the null, decoded by `encoding/json/v2` as in
a body: it sets a pointer, map, slice or interface to nil, and any other value to its zero value, also one that the body
set. In a string, which cannot be nil, it is the word: a person can be named
Null, and neither a browser nor a v1.51 client adds quotes. The word in double quotes is always the word, which is how
`EncodeDeepObject` writes it, whatever the type. It puts a pair of quotes around a text that is the word in quotes
already, and the decoder strips one pair, so every text survives. No other value is stripped: the quotes of
`?q="red shoes"` are the caller's.

`[]` and `{}` are an empty list and object where text does not fit, as in a list or a map, and a v1.51 client sends
`tags=[]` for an empty list. An `any` and a type that decodes itself may hold them as text, so there they are the text,
other than in an element of a list, where the encoder quotes the text.

A number field with the `,string` tag option parses its value as any other, since the encoder writes the number's text
either way. `encoding/json/v2` refuses the option on a string or a bool field, which the body would refuse too.

Guessing the types from the outside was tried twice and dropped. A walk that guessed each value's type from the
target and corrected wrong guesses from the path in a type error could not find every value: v2 leaves the path
empty for an error from a type's own `UnmarshalJSON`, and v1 leaves out slice indexes and map keys. Checking each
value alone against a zero value of the target, and then decoding one document, typed every value correctly but kept
the document's replacement of map values and slices, and took five decodes for a request with a zip code.

A type that decodes itself cannot be walked into. When arguments continue below one, such as `price[amount]=5` and
`price[currency]=USD` for a `Money` type with its own `UnmarshalJSON`, they are written as one JSON object, `true`,
`false`, `null` and numbers as literals, `[]` and `{}` too in a list, and anything else as strings, and decoded into it.

Each value that `encoding/json` decodes, and each object written for a type that decodes itself, gets a buffer of its
own. `UnmarshalJSON` and `UnmarshalText` receive slices of it, and a method that keeps its input breaks their contract
but is a common mistake. With a pooled or shared buffer it would hold bytes that a later value or request overwrites,
one user's value turning into another's. `TestHttpx_DeepObjectUnmarshalerKeepsInput` pins it.

A key or a value that is not valid UTF-8 is a 400, as invalid UTF-8 in a JSON body is.

`BenchmarkHttpx_DecodeDeepObject` measured about 240ns for two integers, 250ns for a zip code and an integer, and
480ns for three arguments one of which is nested. A value that `encoding/json` decodes costs one or two decodes of
that value alone. `TestHttpx_DeepObjectValueParsing` bounds the calls to a type's `UnmarshalJSON` at two per value.

### `SetPathValues` / `PathValues` round-trip uses Go 1.22 `r.PathValue`

`SetPathValues(r, routePath)` parses the request's actual path against the parameterized route (`/obj/{id}/{path...}`)
and stores values via `r.SetPathValue(name, value)`. `PathValues(r, routePath)` reads them back into `url.Values` for
downstream merging into the input struct. The framework relies on Go 1.22's first-class path values for storage rather
than maintaining a side map.

`pathArgument` parses a route's segment for both, and for `FillPathArguments`, so that the three agree on the name of an
argument. One that reads a name the others do not write leaves the argument empty, with no error.

Greedy arguments `{name...}` capture the entire path tail. An argument without a name, `{}`, is not one: `sub` refuses
it in a route.

### `JoinHostAndPath` lets the route's port override the host's

The host may carry a port. A route with a port of its own (`:444/x`) replaces the host's port rather than being
appended to it, as a route with a host of its own (`//other.host/x`) replaces the host. The route's port is where the
endpoint subscribes and what `gencreds` grants, so the declared route wins, and the host's port applies only to a
route that names none. The copy of the function in `define` follows the same rule. A generated client's request
with a host that names a port is refused by `pub.Confine`, so for a generated client a route without a port always
means `:443`.

The host `*` of a route on every host, as in `//*:435/{path...}`, is the exception: it stands for the host it is joined
with, as a route without a host does. A subscription on such a route receives the requests to every host, and a call of
its endpoint goes to one host, the generated client's own or the one that `ForHost` gives, which `pub.Confine` and the
grants then compare with. `sub` and `gencreds`, which need the `*` itself, read it from the route. Only the exact host
`*` is special: `//*.example/x` names the literal host `*.example`.

### `FillPathArguments` and `ResolveURL` unescape `{` and `}`

`url.Parse` percent-encodes braces (`{` -> `%7B`, `}` -> `%7D`), which is correct for arbitrary URLs but breaks
Microbus's parameterized-route format. `ResolveURL` restores the literal braces of the path (`utils.UnescapeBraces`), as
the options of `pub` that set the URL do. Do not restore those of the query: it has no path arguments, and is sent as
the caller wrote it.

`FillPathArguments` lifts query-string values into matching `{name}` placeholders before publishing - so a client can
pass path args as either part of the URL or as query args, and the framework normalizes.

`FillPathArguments` parses the query only when the path has a path argument, and returns any other URL as it is. Do not
encode the query of such a URL again: it can take three times the length, such as of a comma as `%2C`, and with the
headers outgrow what a message on the bus sets aside for them, and its arguments change order, which breaks a signature
over the query. A query that it cannot parse, such as one with an invalid escape or a `;` separator, is a 400, since the
URL is the caller's.

### `ParseURL` leaves out the scheme's default port

The canonical URL names a port only when it is not the scheme's default: `https://example.com:443/x` canonicalizes to
`https://example.com/x`, while `:444` and `:80` over `https` stay. HTTP does the same (RFC 9110, section 7.2): the
`Host` header mirrors the URL's authority and omits the default port, as browsers and standard clients send it. The
connector writes the canonical URL into the request line, so a handler sees the request as a standard HTTP server
would show it, with `r.Host` and `r.URL` free of `:443`. The HTTP ingress likewise leaves the client's `Host` as it
arrived.
Stripping an explicit default port, rather than only declining to add one, keeps one canonical form per URL, which
matters to anything keyed by it, such as the connector's locality cache. An empty port, as in `example.com:/x`, is
stripped too, since HTTP reads it as the default (RFC 9110, section 4.2.3).

Where a number is needed, `EffectivePort` supplies the default: the port segment of a NATS subject, a subscription's
`Port`, `gencreds`' grants, the ingress's internal-port firewall, and the OpenAPI portal's port filter. A handler that
reads `r.URL.Port()` gets the empty string for the default port, as it would behind `net/http`, and reads
`EffectivePort(r.URL)` instead when it needs the number.

### `ParseURL` rejects backticks

`ParseURL` rejects URLs containing the backtick character (`` ` ``) up front. The reason is that Go raw-string literals
are delimited with backticks; allowing them inside URLs would mean a URL embedded in source code via a raw string could
break the string boundary. Rejecting them is a small defense that lets Microbus URLs round-trip safely through Go raw
strings without escaping concerns.

### `SetRequestBody` content-type sniffing for raw bytes/strings

When the body is `[]byte` or `string` and no `Content-Type` is set, `SetRequestBody` sniffs:

1. If the body starts with `{` and ends with `}`, or with `[` and `]`, and is valid JSON (`jsontext.Value.IsValid`) ->
   `application/json`.
2. Otherwise `http.DetectContentType` (the standard library's MIME sniffer).

This is why a string `"{"foo":1}"` posted via the egress proxy automatically gets the right content type without the
caller setting it. `url.Values` and `QArgs` always force `application/x-www-form-urlencoded`. Anything else is
JSON-marshalled with `application/json`.

### `FragRequest` short-circuits when body is a `BodyReader` and fits

`NewFragRequest` has two paths: if the body is already a `BodyReader` and its bytes fit within `fragmentSize`, it sets
`noFrags=true` and skips the fragment-array allocation entirely - `Fragment(1)` returns the original request with only
its framing fields set. For other readers it consumes via `io.LimitReader` until EOF. This is the common-case fast path;
non-`BodyReader` bodies always pay for the read-through.

On the fast path the fragmentor sets both the `Content-Length` header and the typed `ContentLength` from the body's
length, and replaces an empty body with `http.NoBody`. `WriteProxy` frames a request by the typed field and treats a
non-nil body with a zero `ContentLength` as unknown length, so without this an empty body would go out chunked, and a
body whose typed length was never set would go out chunked too.

### `DefragRequest` tolerates out-of-order fragment arrival

`DefragRequest.Add` stores fragments by index; arrival order doesn't matter. `Integrated()` walks 1..maxIndex and errors
if any are missing. The integrated body is built with `io.MultiReader` over the per-fragment readers - no big buffer
copy. The result is set onto fragment 1's request (so headers come from the first fragment), with `Content-Length`
summed across fragments.

This is what allows the connector's NATS subscriber to call `Add` from its receive callback without sequencing.

`Add` also enforces the framing rather than trusting the sender: the receiver reassembles a transfer sized by its
declared fragment count (`connector/CLAUDE.md`, "Fragment reassembly"). The count is pinned from the first fragment
seen: a later fragment declaring a different `max`, an index outside `1..max`, or a duplicate index is rejected instead
of silently rewriting the declared size or double-counting `arrived` (which would let completion fire with fragments
genuinely missing). `DefragResponse.Add` enforces the same. On a rejection, the connector drops the whole
transfer and fails it with the error.

### `SetRequestBody` sets `GetBody`

Go's HTTP client calls `GetBody` to send the body again when a 307 or a 308 redirects the request. Replacing the body
without it would resend the old one, and a request that never had it would get the redirect as its response.

### `SetRequestBody` closes the reader it reads, the reassemblers close nothing

`SetRequestBody` reads an `io.Reader` body to its end and closes it if it is an `io.Closer`, whether or not the read
succeeds, so a caller that hands over a file or a network body never has to work out which path was taken.
`NewRequestWithContext` closes it the same way once its URL parses. A URL that does not parse fails before the body
is accepted and leaves the body with the caller, as `http.NewRequestWithContext` does.

`DefragRequest` and `DefragResponse` take no ownership of fragment bodies. The integrated body reads them in sequence,
and closing it does not close them, so a caller holding resource-backed fragment bodies closes them itself, including
those of a transfer it abandons. Taking ownership would mean an integrated body that closes every part and a disposal
method for an abandoned transfer, which the connector would call on every drop for nothing: its fragments are
`BodyReader`s over message bytes, whose `Close` is a no-op, and it is the only caller of the reassemblers.

### `CertStore` matches on SAN, not on file name

`CertStore` serves TLS certificates by SNI from `{token}-cert.pem` / `{token}-key.pem` pairs in a directory. The file
name only pairs a cert with its key (by sharing the full prefix portion before `-cert.pem` / `-key.pem`); certificate
matching is done on the parsed leaf's `DNSNames`, not on the file name. The reason is correctness: a Go TLS listener can
already select among many certificates per handshake via SNI (`tls.Config.GetCertificate`), and a misnamed file should
never be able to cause a wrong-certificate mis-serve. SAN-driven matching makes that impossible by construction, and
wildcard plus multi-SAN certificates work without special handling.

The token used for port-default detection is the substring after the **last** `-` in the prefix portion. That makes both
`443-cert.pem` and `httpingress-443-cert.pem` resolve to token `"443"`, which lets a deployment that uses a
service-name prefix coexist or migrate without renaming any files. Two files claiming the same numeric token resolve via
newest `NotBefore`, same tiebreak as SAN collisions.

Resolution is exact SAN, then wildcard, then the listener's port-named default (a cert whose token parses as the
listener's port), then the server-wide default (`cert.pem` + `key.pem`, no token at all). With no match the handshake
fails closed - a wrong certificate is worse than a clean handshake failure. The numeric-token convention preserves the
legacy "one cert per port" deployment style; the no-token convention exists for a single solution-wide cert (for example
a SAN cert covering all public hostnames) that doesn't want to be named after a port. A pair named for no port whose
certificate holds no DNS name, such as one issued to an IP address only, is matched by nothing and never served, so the
store loads it with a warning naming the file rather than silently.

The index holds every certificate that loads, whatever its dates, and `Get` picks among the candidates by their dates on
each handshake (`pickCert`): the first valid one in order of preference, else the first expired one, never one that is
not valid yet. So a change of certificate needs no reload. Do not leave certificates out of the index by their dates
instead: no file changes when one becomes valid or expires, so the index would need a rebuild at each such moment, and
the poll a timer for it, kept right through manual reloads and failed listings. Back-to-back certificates change over at
the moment that the old one expires, so any delay refuses clients.

An expired certificate still serves where nothing valid would. A client that checks dates refuses it, but says why, and
an SMTP sender often does not check. For a name, an expired match goes before a port's default or the server-wide one,
which would be a certificate of another name. A certificate that is not valid yet does not serve even alone: where it is
the only one that could serve a port, the port has none, and the ingresses refuse to open it.

### `CertStore` checks its directory periodically

`Watch` checks the directory once a minute by default (`SetPollInterval`, set before `Watch`) and reloads the index
when the contents of the cert and key files changed. Do not watch the directory with fsnotify instead: its backends
report the same operation differently from one platform to the next. A Kubernetes Secret or ConfigMap volume links
each file through a `..data` symlink to a timestamped directory, and updates by renaming a new `..data_tmp` symlink
over `..data`, so no event of the update names a cert or key file, and on macOS the watcher missed the swap even with
a filter widened to `..` entries. A network filesystem reports no events at all. A periodic check of the contents
sees every rotation the same way on every platform: a rewritten file, a new file renamed over an old one, or a swapped
directory the files link through. `TestHttpx_CertStoreWatchSeesSymlinkSwap` swaps `..data` between two versions that
already exist. The cost is a read of the tracked files, a few kilobytes each, per check.

A completed rotation is picked up within the interval plus the time to read the files. Certificates are renewed
weeks before they expire, so a minute costs nothing there. Withdrawal takes as long: a certificate whose files or
directory are removed, because its key leaked for instance, keeps serving for up to the interval. A program that holds
its own store can call `ReloadIfChanged` for an immediate reload, as the HTTP and SMTP ingresses do before they apply
a config change to their ports.

While something is wrong, the next check comes sooner. Two statuses decide it, kept apart. A skipped pair belongs to the
snapshot an index was built from, so the published index records it and never changes after publication; it lasts until
a rebuild publishes a new index, whoever runs it (`Load`, `ReloadIfChanged` or the poll), and so survives checks that
find the same broken pair and rebuild nothing. A failed listing belongs to the latest scan, so the store keeps it next
to the index, and a listing that succeeds again clears it even when the files are unchanged. While either is set, the
next check comes after the retry interval: two seconds, or the poll interval if that is shorter, doubling on each check
that changes nothing, up to the poll interval. A rebuild or a newly failed listing restarts it at two seconds, so a pair
caught mid-rotation is not left a minute behind an older pair that stays broken. A manual `ReloadIfChanged` between
checks publishes at once and leaves the poll's timer as it is, but its rebuild still counts: the store records any
rebuild or newly failed listing since the poll's last check, and the poll's next check restarts the retry interval for
it, so a pair a manual reload dropped mid-rotation gets the quick re-check too. `nextCertCheck` holds the schedule, and
`TestHttpx_CertStoreRetrySchedule` drives it.

A check that lands between a rotation's writing of a cert and of its key publishes the index without that pair, as
any reload of a broken pair does (next section). The pair is unavailable for the rest of the writer's gap, plus up to
one retry interval and the scan, during which a handshake for it falls back to a default certificate or fails. Waiting
for two identical readings before publishing was considered and dropped: two readings can agree on a new certificate
and the old key when the key comes more than the wait later, and the wait would need a lock held through it.
`TestHttpx_CertStoreRotationGap` writes the key after a check has dropped the pair.

`ReloadIfChanged` is the synchronous action, unit-testable without timing or goroutines, and `Watch` only schedules it.
One mutex, held from listing the directory through publishing the index, serializes `Load`, `ReloadIfChanged` and the
poll, so an older snapshot cannot publish after a newer one and restore a withdrawn certificate. No callback runs under
it: the warnings and the reload's info record are collected during the build and logged after the mutex is released, so
a `CertLogger` that calls back into the store cannot deadlock it, and the state behind a warning is recorded before the
warning is logged, so a callback that reloads does not repeat it. The poll checks its context after taking the mutex, so
a cancelled `Watch` does not start another scan; `Load` and `ReloadIfChanged` run whatever their context, since they
report no error. The index is swapped via `atomic.Pointer`, so `Get`, called on every handshake, takes no lock.

### A `CertStore` reload serves what the directory holds

Each reload rebuilds the index from the files alone. A pair that fails to load, such as a malformed file, a file that
cannot be read, or a key that does not match its certificate, is skipped with a warning naming the file and the error,
and drops out of the index even if an earlier load served it. The store does not keep the last pair that loaded. That
would leave the running store disagreeing with the directory, and the next restart, which loads only what is on disk,
would drop the pair anyway, at a time nobody connects with the change that broke it. It would also keep serving a key
its replacement was meant to retire, which matters most when the key was replaced because it leaked. The HTTP ingress
treats its listener config the same way: the config is the target, and the ingress never falls back to an earlier one
that worked.

A directory that cannot be listed is not a directory that holds nothing. The scan lists it with `os.ReadDir`, whose
errors `filepath.Glob` would hide, and a listing that fails for any reason but a missing directory (permission denied,
an I/O error, a stale network handle) keeps the current index, warns once until a listing succeeds again, and has the
poll retry. That is not the last pair that loaded: the listing says nothing about what the directory holds, and a
listing that succeeds and finds a pair gone removes it. A missing directory does hold nothing, so its certificates are
withdrawn, with one warning until the directory returns. Treating it as unavailable would keep a deliberately removed
directory's certificates serving indefinitely, and an unmounted volume lists as an empty mount point, which withdraws
the same. `Load` with a directory it cannot list publishes an empty index, since there is nothing to keep. An empty
directory argument means the working directory, which `NewCertStore` stores as `"."`, since `os.ReadDir("")` fails and
the HTTP ingress passes `""`.

A pair read mid-write heals at the next check, because the write that completes it changes the content. The
fingerprint is a hash of the files' contents, not of their sizes and modification times. A file rewritten in place to
the same size within the filesystem's timestamp granularity, or written by a tool that sets the final size before the
content, keeps both, so a reload that read it mid-write would never be repeated. A renewed certificate often has
exactly the length of the one it replaces. The fingerprint is taken from the same bytes the index is parsed from, so a
change that lands after they are read always differs from it. `TestHttpx_CertStoreReloadComparesContent` completes a
file at the same size and modification time. A rotation that stops partway leaves a broken pair on disk, and the
index reflects it until the files are fixed.

The store reads only the certificates and the key that pairs with each, and only regular files, followed through their
symlinks. A read of a named pipe blocks until something writes to it, and cancelling `Watch` cannot interrupt a blocked
read, so a stray pipe would hold up `Load`, and with it the HTTP ingress's startup, or stop the poll for good. A key
with no certificate is therefore not read at all, and a non-regular cert or key is skipped with a warning. The default
pair is looked up by its path, `cert.pem` and `key.pem`, rather than among the listed names, so a filesystem that
ignores case serves `CERT.PEM` as the default, as `filepath.Glob` would. Only a missing `cert.pem` is absent: a lookup
that fails for another reason, such as a directory whose entries cannot be accessed, makes the default pair one that
cannot be read, which warns and has the poll re-check soon. The check leaves a race: a path replaced between the
`os.Stat` that checks it and the `os.ReadFile` that reads it can still open a pipe. Closing it takes an open with
`O_NONBLOCK` and a check of the opened file's mode, which is platform-specific, and the race needs the path swapped for
a pipe within that window. `TestHttpx_CertStoreKeyWithoutCertNotTracked` pins the paired reads, and
`TestHttpx_CertStoreWarnsOnUnreadableCert` the check, with a directory where a certificate should be.

### `CertStore` lives in `httpx`, not in the ingress

The cert store is a public package primitive rather than internal to `coreservices/httpingress` because any microservice
that terminates TLS - not just core ingresses - has the same correctness needs (SAN-driven matching, dynamic rotation,
server-wide default). Putting it in `httpx` lets downstream code wire `tls.Config{GetCertificate:
store.GetCertificate(port)}` on its own listener without rewriting the loader. The `CertLogger` interface matches the
connector's `LogInfo`/`LogWarn` signatures so a microservice's `*Service` satisfies it directly with no adapter.

The store deliberately takes no service-name parameter. Co-located TLS microservices in the same process share the cert
pool by default - SAN and per-port matching disambiguate which cert wins per handshake, so namespace fencing via a file
prefix is rarely necessary. Operators who need real isolation between microservices point each store at a distinct
directory.

Caveat: this only helps consumers whose TLS termination accepts a `tls.Config.GetCertificate` callback. The HTTP
ingress and the SMTP ingress, whose SMTP library takes a `tls.Config`, both do.

