## Design Rationale

### `ValidateHostname` is identity-strict, single-purpose, and not lenient

`httpx.ValidateHostname` is the single source of truth for what a canonical Microbus identity hostname looks like: lowercase letters, digits, dots, and hyphens only (`^[a-z0-9-]+(\.[a-z0-9-]+)*$`), length ≤ 252, no leading or trailing dot, no consecutive dots, no `id-` or `loc-` first segment, not equal to `all`, no `.all` suffix. Callers are responsible for normalization - the validator does not trim or lowercase, and errors on non-canonical input.

The strict rules exist to keep the wire format unambiguous:

- **No underscore.** `_` is reserved as the flat-form encoding of `.` inside NATS subject segments (see `connector/CLAUDE.md`'s "Subject encoding" section). Allowing `_` in identity hostnames would silently collide on round-trip - `my_service.core` and `my.service.core` both flatten to `my_service_core`, and the un-flatten side picks the wrong one.
- **No `id-` or `loc-` first segment.** Those prefixes are reserved for the per-instance and locality slots in the NATS subject layout. A hostname starting with either would collide with the publisher's slot extraction.
- **No `all` or `*.all`.** `all` is the broadcast hostname used by the control plane; `<id>.all` is how broadcast addressing routes to a specific instance.
- **Lowercase only.** Keeps the canonical identity form unambiguous. The framework already lowercases hostnames in subject construction, so accepting mixed case at registration time would just delay the normalization to a less-obvious place.

`ValidateHostname` is intentionally narrow. It does not have variants for "loose" or "route" hostnames, and `httpx` exposes no other hostname helpers - the package owns the *what* of a valid Microbus identity and nothing more. Higher-level packages (notably `sub` for subscription route hostnames) sometimes need to accept a slightly looser shape; they handle that with their own preprocessing on top of this validator. See `sub/CLAUDE.md` for how subscription routes wrap a translation step around the strict check.

The HTTP ingress proxy, by contrast, performs no hostname validation at all - it lowercases the host segment of an incoming URL and lets `Publish` fail naturally when an unrecognized hostname produces no responders.

### Three magic field names drive reflection-based payload routing

`HTTPRequestBody`, `HTTPResponseBody`, and `HTTPStatusCode` are recognized by `ReadInputPayload` / `WriteInputPayload` / `ReadOutputPayload` / `WriteOutputPayload` via `reflect.FieldByName` lookup. They are not types or interfaces - they are well-known *string* names that the reflection layer matches against:

- **`HTTPRequestBody`** on an input struct reroutes body parsing into that field instead of the parent struct, and on the outbound side reroutes only that field into the body (other fields go into the query string).
- **`HTTPResponseBody`** on an output struct reroutes response-body decoding into that field instead of the parent.
- **`HTTPStatusCode`** on an output struct receives the response status code (read side) or sets the response status code (write side) via `Int` semantics, so the field type must be `int`.

The string-name convention exists because Go does not allow struct tags on *function arguments*, and the framework's typed-endpoint signatures are function arguments - there is no syntactic surface to attach a `microbus:"body"` tag to. The magic names are the only available channel for expressing this contract in pure Go signatures. Renaming any of these fields silently disables the magic; there is no compile-time check.

### Input payload precedence: path < body < query

`ReadInputPayload` populates the input struct in this order:

1. Path arguments via `DecodeDeepObject` (so path args set the initial values).
2. Body via `ParseRequestBody` (JSON or form, overwriting path values where they collide).
3. Query string via `DecodeDeepObject` (overwriting both).

Last write wins. So a query-string argument can override a body field, which can override a path arg. This is deliberate but easy to forget when debugging "why did the query value take effect?"

### `BodyReader` is the framework's reusable-buffered body

`BodyReader` wraps a `[]byte` as both an `io.Reader` and `io.Closer`, plus exposes `Bytes()` and `Reset()`. It exists because the framework needs to:

1. **Read the body more than once.** The connector's request handler may parse headers, dispatch, and re-parse the body during defragmentation. `Reset()` rewinds without reallocating.
2. **Hand the underlying bytes to optimization paths.** `Copy` and `NewFragRequest` both type-assert `Body.(*BodyReader)` and operate on the raw byte slice when possible.

`Close()` is a no-op - there's nothing to close, but the type satisfies `io.ReadCloser` for `http.Request.Body` / `http.Response.Body`. The connector substitutes `BodyReader` into incoming requests when it has a buffered body to give them; user handlers can therefore depend on `Reset()` working on inbound requests but should not depend on it on arbitrary `io.ReadCloser` bodies.

The bytes behind `Bytes()` are shared, and read-only by contract. The short-circuit transport hands a single
in-process recipient the sender's own `*http.Request`, so its `BodyReader` wraps the caller's bytes, which
`pub.Body` takes without copying. When several in-process handlers match, the request is serialized once and every
recipient's `BodyReader` wraps the same buffer. Sharing is what makes in-process delivery cheap, so the bytes are not
copied per recipient. Instead, framework code reads them and never writes them, and the usual ways of reading a body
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

The body boundary is taken from the parser itself (the bytes the `bufio.Reader` consumed for the header), not from
a separate search for `\r\n\r\n`. The standard parser also accepts bare `\n` line endings, so a separate search could
disagree with it about where the header ends, and an earlier version fell back to the unvalidated standard parse
whenever its search failed. With one boundary, every request goes through the same checks before the connector
acks and dispatches it.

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

### `Copy` transfers byte ownership when possible

When both the source `*http.Response.Body` is a `BodyReader` and the destination `http.ResponseWriter` is a `*ResponseRecorder` (and the recorder is empty), `Copy` constructs the recorder's buffer *directly over the BodyReader's unread bytes* - `bytes.NewBuffer(br.take())` - instead of copying. The comment in code calls this "somewhat risky: bytes are now owned by the buffer." After this transfer, mutating either side affects the other.

The motivation was reducing memory churn on the request hot path - which on a busy ingress proxy or service mesh is the biggest source of allocator pressure. If you call `Copy` and then mutate the source's body bytes downstream, expect surprises.

The transfer takes only the bytes not yet read and moves the source's reader to the end, which is what the other
paths do: they stream from the read position with `io.Copy`. A caller that read part of a body before `Copy`
therefore gets the rest of it, whatever the body type and whatever the writer. Taking the whole buffer instead
would make the payload depend on the writer, and `Copy` cannot rewind a body that is not a `BodyReader`, so the
read position is the only rule that holds for every body. The framework's other `BodyReader` shortcuts
(`SetRequestBody`, `NewFragRequest`, `NewFragResponse`, and the connector's per-attempt request body) use the whole
buffer. The framework only hands them bodies nobody has read.

The same fast path adopts the source's header map when the recorder has no headers yet, and `ResponseRecorder.Result` returns the recorder's own header map rather than a copy. Both are ownership transfers, not shared views: the contract is that the source response is not used after `Copy`, and that `Result` is taken once, after the last write. Every framework caller follows it - the ingress drops the bus response after copying it, each recorder-based middleware drops its inner recorder after copying its result, and the connector discards its recorder once the response is sent. Cloning instead was measured at about 1060ns, 10 allocations and 1200 bytes per `Copy` for a 12-key header, against 150ns, 5 allocations and 216 bytes for adopting the map, and a response pays that once per recorder layer it crosses. A violation across goroutines shows up as a data race, as the connector's post-delivery header read did before it was moved ahead of the handoff, so the race detector catches that kind. A violation within one goroutine does not: editing the source response after `Copy`, or taking a second `Result` after more writes (which rewrites the first result's `Content-Length` header while its `ContentLength` field keeps the old value), silently changes the other side, so the godoc contract is the only protection there.

A nil source header map is not adopted, since a nil `Header()` would panic on the next write to it, including the one `Result` makes to set `Content-Length`.

### `DecodeDeepObject`: bracket and dot notation are interchangeable

`DecodeDeepObject(values, target)` accepts both `a[b][c]=v` and `a.b.c=v` for the same key path. The first step normalizes brackets to dots (`strings.ReplaceAll("[", ".")` and drop `]`), so callers don't need to pick one syntax. This matches the OpenAPI deepObject style on the input side and the human-friendly dot style on the output side.

Because the two notations are aliases, two distinct keys can name the same field (`a[b]=1&a.b=2`), and a key can name
a field that another key nests into (`a=1&a[b]=2`). Either is rejected with a 400 that names the field, rather than
resolved by precedence. The keys come from a Go map, so any overwrite rule would depend on iteration order and decode
the same request differently from one call to the next, and a proxy or WAF in front may already have resolved the
duplicate its own way. Once sorted, a key sits next to its extensions, so comparing neighbors catches every colliding
pair. A repeated identical key (`a=1&a=2`) is not a conflict: `url.Values` holds its values in order and the last one
wins, as with `url.Values.Get`. The check runs within one source, so the path < body < query precedence of
`ReadInputPayload` is unchanged.

### Sequential integer keys decode as arrays, not objects

If a decoded sub-tree has keys exactly equal to `"0"`, `"1"`, ..., `"len-1"` (no gaps, contiguous from 0), it is converted to a slice rather than a map. So `x[0]=a&x[1]=b&x[2]=c` becomes `{"x": ["a","b","c"]}`, not `{"x": {"0":"a","1":"b","2":"c"}}`.

A gap or out-of-range key disables the conversion for that sub-tree - `x[1]=b` alone produces a map, since "0" is missing. Nested sub-trees are evaluated independently.

### `DecodeDeepObject` writes the JSON itself, typed by the target

`DecodeDeepObject` turns the arguments into one JSON document and hands it to `json.Unmarshal`, so the target's own
JSON behavior applies: tags, `UnmarshalJSON`, `UnmarshalText` and nested types. It normalizes and sorts the keys and
writes the document straight into a buffer sized from the keys and values, rather than building a tree of maps and
marshaling it. The sort goes segment by segment, digits first by numeric value. That makes the output deterministic,
puts each key next to its extensions for the conflict check, and lists array indexes in order. An empty input returns
at once, because every functional endpoint decodes its path arguments and its query string even when both are empty.

The buffer is a plain allocation, not a pooled `mem` block, and each retry writes a new one. `json.Unmarshal` hands
a target's `UnmarshalJSON` and `UnmarshalText` slices of the buffer. A method that keeps its input breaks their
contract but is a common mistake, and with a pooled buffer it would hold bytes that a later request overwrites, one
user's value turning into another's. Checking the target type for such methods cannot settle it: an interface field
that holds a pointer decodes into the pointer's type, which the static type does not show. At query-string sizes the
pool measured no faster, so it bought nothing for the risk. `TestHttpx_DeepObjectUnmarshalerKeepsInput` pins it.

A query value has no type of its own: `?x=42` may mean a number or the string `"42"`. A `true`, `false` or
number-like value is written as a JSON string when its target takes a string (a string kind, a `[]byte`, a
`TextUnmarshaler`, or a field with the `,string` option) and as a literal otherwise. `null` is always null and any
other value is always a string. Number-like values are written verbatim, so large integers keep their precision. The
target is found by walking the target type alongside the keys: struct fields by json tag name, including fields
promoted from embedded structs, matched exactly and then regardless of case, and the element type of slices and maps.
A value whose target is an interface, or a type with its own `UnmarshalJSON`, is written as a literal.

The decision has to be made per value. Deciding per document, by retrying the whole document with every value as a
string, fails as soon as one request mixes a number-like string with a number, such as `?zip=94110&count=5` into a
string `Zip` and an int `Count`: the retry fixes `zip` and breaks `count`.

The walk only approximates how `encoding/json` resolves fields. The v1 and v2 engines differ in the details
(case-insensitive precedence, a struct embedded more than once, the `case:` and quoted-name tag options), and a build
can select either engine, so the walk does not try to match one exactly. A wrong guess costs a retry rather than an
error. An `*json.UnmarshalTypeError` names the rejected field in `Field` and the Go type that wanted it in `Type`, and
the decoder switches the number-like and boolean values at that path between string and literal, then decodes again.
The v2 engine reports the exact input path (`items.0.name`). The v1 engine reports struct names without indexes or map
keys (`items.name`, `tags`), so a path also matches the values under it, and the match ignores case. Each retry
changes at least one value, and there is at most one retry per argument.

### `SetPathValues` / `PathValues` round-trip uses Go 1.22 `r.PathValue`

`SetPathValues(r, routePath)` parses the request's actual path against the parameterized route (`/obj/{id}/{}`) and stores values via `r.SetPathValue(name, value)`. `PathValues(r, routePath)` reads them back into `url.Values` for downstream merging into the input struct. The framework relies on Go 1.22's first-class path values for storage rather than maintaining a side map.

Unnamed path arguments - bare `{}` - are auto-named `path1`, `path2`, ... in left-to-right declaration order. Greedy arguments `{name...}` capture the entire path tail.

### `FillPathArguments` and `ResolveURL` unescape `{` and `}`

`url.Parse` percent-encodes braces (`{` → `%7B`, `}` → `%7D`), which is correct for arbitrary URLs but breaks Microbus's parameterized-route format. `ResolveURL` does a post-pass `ReplaceAll` to restore the literal braces. `FillPathArguments` lifts query-string values into matching `{name}` placeholders before publishing - so a client can pass path args as either part of the URL or as query args, and the framework normalizes.

### `ParseURL` rejects backticks

`ParseURL` rejects URLs containing the backtick character (`` ` ``) up front. The reason is that Go raw-string literals are delimited with backticks; allowing them inside URLs would mean a URL embedded in source code via a raw string could break the string boundary. Rejecting them is a small defense that lets Microbus URLs round-trip safely through Go raw strings without escaping concerns.

### `SetRequestBody` content-type sniffing for raw bytes/strings

When the body is `[]byte` or `string` and no `Content-Type` is set, `SetRequestBody` sniffs:

1. If the body starts with `{` and ends with `}` and `json.Unmarshal` to `map[string]any` succeeds → `application/json`.
2. If the body starts with `[` and ends with `]` and `json.Unmarshal` to `[]any` succeeds → `application/json`.
3. Otherwise `http.DetectContentType` (the standard library's MIME sniffer).

This is why a string `"{"foo":1}"` posted via the egress proxy automatically gets the right content type without the caller setting it. `url.Values` and `QArgs` always force `application/x-www-form-urlencoded`. Anything else is JSON-marshalled with `application/json`.

### `FragRequest` short-circuits when body is a `BodyReader` and fits

`NewFragRequest` has two paths: if the body is already a `BodyReader` and its bytes fit within `fragmentSize`, it sets `noFrags=true` and skips the fragment-array allocation entirely - `Fragment(1)` returns the original request with only its framing fields set. For other readers it consumes via `io.LimitReader` until EOF. This is the common-case fast path; non-`BodyReader` bodies always pay for the read-through.

On the fast path the fragmentor sets both the `Content-Length` header and the typed `ContentLength` from the body's length, and replaces an empty body with `http.NoBody`. `WriteProxy` frames a request by the typed field and treats a non-nil body with a zero `ContentLength` as unknown length, so without this an empty body would go out chunked, and a body whose typed length was never set would go out chunked too.

### `DefragRequest` tolerates out-of-order fragment arrival

`DefragRequest.Add` stores fragments by index; arrival order doesn't matter. `Integrated()` walks 1..maxIndex and errors if any are missing. The integrated body is built with `io.MultiReader` over the per-fragment readers - no big buffer copy. The result is set onto fragment 1's request (so headers come from the first fragment), with `Content-Length` summed across fragments.

This is what allows the connector's NATS subscriber to call `Add` from its receive callback without sequencing.

`Add` also enforces the framing rather than trusting the sender: the receiver reassembles a transfer sized by its declared fragment count (`connector/CLAUDE.md`, "Fragment reassembly"). The count is pinned from the first fragment seen: a later fragment declaring a different `max`, an index outside `1..max`, or a duplicate index is rejected instead of silently rewriting the declared size or double-counting `arrived` (which would let completion fire with fragments genuinely missing). `DefragResponse.Add` enforces the same. A rejection is the connector's cue to tombstone the whole transfer.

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

`CertStore` serves TLS certificates by SNI from `{token}-cert.pem` / `{token}-key.pem` pairs in a directory. The file name only pairs a cert with its key (by sharing the full prefix portion before `-cert.pem` / `-key.pem`); certificate matching is done on the parsed leaf's `DNSNames`, not on the file name. The reason is correctness: a Go TLS listener can already select among many certificates per handshake via SNI (`tls.Config.GetCertificate`), and a misnamed file should never be able to cause a wrong-certificate mis-serve. SAN-driven matching makes that impossible by construction, and wildcard plus multi-SAN certificates work without special handling.

The token used for port-default detection is the substring after the **last** `-` in the prefix portion. That makes both `443-cert.pem` and `httpingress-443-cert.pem` resolve to token `"443"`, which lets a deployment that previously used a service-name prefix coexist or migrate without renaming any files. Two files claiming the same numeric token resolve via newest `NotBefore`, same tiebreak as SAN collisions.

Resolution is exact SAN, then wildcard, then the listener's port-named default (a cert whose token parses as the listener's port), then the server-wide default (`cert.pem` + `key.pem`, no token at all). With no match the handshake fails closed - a wrong certificate is worse than a clean handshake failure. The numeric-token convention preserves the legacy "one cert per port" deployment style; the no-token convention exists for a single solution-wide cert (for example a SAN cert covering all public hostnames) that doesn't want to be named after a port.

### `CertStore` reload watches the directory, not the files

`Watch` runs an fsnotify watch on the directory rather than on individual files. Real cert-rotation deployments use atomic-rename or symlink-swap to install new files (Kubernetes secret mounts, certbot), and a file-level watch misses or double-fires on those operations; a directory watch reliably sees the `CREATE`/`RENAME` event for the new entry. Events are filtered to the store's name prefix and the cert/key suffix to ignore unrelated files in the working directory, and debounced for 500ms so the multi-file burst of a single rotation coalesces into one rebuild and a half-written pair is not read mid-rotation.

The pure synchronous `ReloadIfChanged` method exists alongside the goroutine-based `Watch` so that the reload *action* stays unit-testable without timing or goroutines. `Watch` is just the trigger; `ReloadIfChanged` is the action, fingerprint-guarded so spurious events are cheap no-ops. The store's internal index is swapped via `atomic.Pointer` so `Get` (called on every handshake) takes no locks.

### A `CertStore` reload serves what the directory holds

Each reload rebuilds the index from the files alone. A pair that fails to load, such as a malformed file or a key that
does not match its certificate, is skipped with a warning naming the file and the error, and drops out of the index
even if an earlier load served it. The store does not keep the last pair that loaded. That would leave the running
store disagreeing with the directory, and the next restart, which loads only what is on disk, would drop the pair
anyway, at a time nobody connects with the change that broke it. It would also keep serving a key its replacement was
meant to retire, which matters most when the key was replaced because it leaked. The HTTP ingress treats its listener
config the same way: the config is the target, and the ingress never falls back to an earlier one that worked.

A pair read mid-write heals without a retry. The write that completes it fires another directory event and changes the
fingerprint, so the debounced reload rebuilds the index. A rotation that stops partway leaves a broken pair on disk,
and the index reflects it until the files are fixed.

### `CertStore` lives in `httpx`, not in the ingress

The cert store is a public package primitive rather than internal to `coreservices/httpingress` because any microservice that terminates TLS - not just core ingresses - has the same correctness needs (SAN-driven matching, dynamic rotation, server-wide default). Putting it in `httpx` lets downstream code wire `tls.Config{GetCertificate: store.GetCertificate(port)}` on its own listener without rewriting the loader. The `CertLogger` interface matches the connector's `LogInfo`/`LogWarn` signatures so a microservice's `*Service` satisfies it directly with no adapter.

The store deliberately takes no service-name parameter. Co-located TLS services in the same process share the cert pool by default - SAN and per-port matching disambiguate which cert wins per handshake, so namespace fencing via a file prefix is rarely necessary. Operators who need real isolation between services point each store at a distinct directory.

Caveat: this only helps consumers whose TLS termination accepts a `tls.Config.GetCertificate` callback. `coreservices/smtpingress` uses `go-guerrilla`, which loads certs from file paths internally and does not expose such a hook, so it cannot consume `CertStore` without forking the SMTP daemon. It continues with the file-path model.

