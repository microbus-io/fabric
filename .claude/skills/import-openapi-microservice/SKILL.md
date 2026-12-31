---
name: import-openapi-microservice
description: Generates a Microbus microservice that delegates to a remote REST API from its OpenAPI document. Use when the user asks to integrate or delegate to a third-party REST API, to import an OpenAPI or Swagger document given by URL or pasted, or to import more endpoints of one imported before.
license: Apache-2.0
metadata:
  author: microbus.io
---

**CRITICAL**: This skill does NOT define the shape of generated code. It delegates every feature to the
`add-microservice`, `add-function`, `add-web`, and `add-config` skills, the single source of truth for code
shape. This skill only scaffolds the microservice, produces the specs file, picks endpoints, and fills the
one-line delegation body.

**CRITICAL**: The microservice is a faithful one-for-one delegator. Do NOT reshape the remote API: never
split a request body into separate arguments, rename routes, or collapse status codes. Body-bearing
operations use the magic HTTP arguments so the microservice is byte-transparent to its callers.

**CRITICAL**: `openapispecs.json` lives in the microservice's directory and is tracked in source control
(never git-ignored). It is the durable record of the remote API. Re-running this skill imports more
endpoints from the present specs without re-fetching, and skips endpoints already scaffolded.

## Workflow

Copy this checklist and track your progress:

```
- [ ] Step 1: Locate or scaffold the microservice
- [ ] Step 2: Acquire the OpenAPI document
- [ ] Step 3: Generate openapispecs.json
- [ ] Step 4: Add the base-URL and credential configs
- [ ] Step 5: Add the shared request helpers (once)
- [ ] Step 6: Select which endpoints to import
- [ ] Step 7: Generate the complex types
- [ ] Step 8: Declare the endpoints in definition.go
- [ ] Step 9: Generate the boilerplate
- [ ] Step 10: Implement the handler bodies
- [ ] Step 11: Wire the HTTP egress proxy into the app
- [ ] Step 12: Housekeeping
```

The placeholders `myservice`, `MyService`, `myserviceapi` stand for the microservice being generated.

#### Step 1: Locate or Scaffold the Microservice

If a delegator for this API already exists, its `openapispecs.json` and local `CLAUDE.md` record what is
already imported. If the user only wants *more* endpoints, skip to Step 6 (the specs are already present;
do not re-fetch unless the user wants a newer version of the document).

Otherwise follow the `add-microservice` skill. Name the microservice after the remote API itself
(`petstore`, not `petstorewrap`/`petstoreproxy`/`petstoreclient`): in the mesh this microservice *is* that
API's representation, and a suffix leaks an implementation detail into a hostname every caller sees.
"Delegator" describes what it does, never what it is named. Give it a one-line description
(`MyService delegates to the Petstore API.`); Step 3 appends the API's own overview.

#### Step 2: Acquire the OpenAPI Document

Place the document in the microservice directory as `myservice/openapi.src`:

- **By URL**: `curl -fsSL '<url>' -o myservice/openapi.src`. Remember the URL for Step 3.
- **Pasted**: write the pasted content verbatim to `myservice/openapi.src`.

Do not hand-edit it. JSON and YAML are both accepted.

#### Step 3: Generate `openapispecs.json`

```shell
go run github.com/microbus-io/fabric/cmd/genopenapispecs -base-url 'ORIGIN' < myservice/openapi.src > myservice/openapispecs.json
rm myservice/openapi.src
```

The tool is a pure offline filter (`stdin` to `stdout`; never touches the network).

`-base-url` is optional and defaults to the document's first `servers` URL. Real documents often declare a
*relative* server (e.g. `/api/v3`); the tool then warns on `stderr`. Set `-base-url` to that URL's origin
(`scheme://host`) joined with the relative server path, e.g. `https://petstore3.swagger.io/api/v3`. If the
document was pasted with no absolute server and you have no URL, ask the user for the base URL.

The specs file has `info`, `remote{baseURL,security}`, `types{}` (raw JSON Schema keyed by name), and
`endpoints[]` (each with `name, feature, method, route, summary, description, params, requestBody, response`).
`feature` is `function` (JSON or empty body) or `web` (non-JSON body); trust it unless an endpoint is obviously misclassified.

If the specs `info.description` is non-empty, append it to the `Service` godoc and `svc.SetDescription`
after the one-line summary from Step 1, separated by a blank line so it renders as a second godoc
paragraph.

#### Step 4: Add the Base-URL and Credential Configs

Follow the `add-config` skill:

1. **`RemoteBaseURL`**: default `remote.baseURL` from the specs, validation `url`.
2. **Credential**, `secret: true`, no default. Only when `remote.security` is present. Name it for the scheme: `APIKey` (`apiKey`), `BearerToken` (`http-bearer`/`oauth2`), or `BasicAuth` (`http-basic`, value is the `user:password` pair).

#### Step 5: Add the Shared Request Helpers (Once)

Add these helpers to `service.go` exactly once, not per endpoint. They are the only delegation logic;
every handler becomes a single call into them. Add imports `bytes`, `context`, `encoding/json/v2`, `io`, `mime`,
`net/http`, `strings`, `errors`, `github.com/microbus-io/fabric/httpx`, and the `httpegressapi` package.

```go
// remoteURL joins the configured base with an operation path, tolerating a configured base that
// has (or lacks) a trailing slash. path must start with "/".
func (svc *Service) remoteURL(path string) string {
	return strings.TrimRight(svc.RemoteBaseURL(), "/") + path
}

// authenticate injects the remote credential per the specs remote.security. Write its body once,
// keeping only the line for this API's scheme:
//   apiKey header -> req.Header.Set("<name>", svc.APIKey())
//   apiKey query  -> q := req.URL.Query(); q.Set("<name>", svc.APIKey()); req.URL.RawQuery = q.Encode()
//   http-bearer/oauth2 -> req.Header.Set("Authorization", "Bearer "+svc.BearerToken())
//   http-basic -> u, p, _ := strings.Cut(svc.BasicAuth(), ":"); req.SetBasicAuth(u, p)
func (svc *Service) authenticate(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+svc.BearerToken())
}

// newRemoteRequest creates a request to the remote API, without its credential. It refuses a path with a . or .. segment,
// such as from a path argument, which the remote API could resolve to an operation that is not meant to be called.
func (svc *Service) newRemoteRequest(method, rawURL string, body io.Reader) (req *http.Request, err error) {
	req, err = http.NewRequest(method, rawURL, body)
	if err != nil {
		return nil, errors.Trace(err)
	}
	for segment := range strings.SplitSeq(req.URL.Path, "/") {
		if segment == "." || segment == ".." {
			return nil, errors.New("invalid path argument '%s'", segment, http.StatusBadRequest)
		}
	}
	return req, nil
}

// makeFunctionRequest forwards a typed call to the remote API: it sends method+url with an optional
// JSON-encoded in body, decodes the JSON of a 2xx response into out when out is non-nil, and returns the
// remote status code unchanged. The body of any other response is not of the type of out, and is dropped.
// A 2xx response with a body that is not JSON is an error.
func (svc *Service) makeFunctionRequest(ctx context.Context, method, rawURL string, in, out any) (status int, err error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, errors.Trace(err)
		}
		body = bytes.NewReader(b)
	}
	req, err := svc.newRemoteRequest(method, rawURL, body)
	if err != nil {
		return 0, errors.Trace(err)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	svc.authenticate(req)
	resp, err := httpegressapi.NewClient(svc).Do(ctx, req)
	if err != nil {
		return 0, errors.Trace(err)
	}
	defer resp.Body.Close()
	if out == nil || resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, nil
	}
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, errors.Trace(err)
	}
	if len(respBody) == 0 {
		return resp.StatusCode, nil
	}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json") {
		return 0, errors.New("the remote API responded with '%s' rather than JSON", mediaType, http.StatusBadGateway)
	}
	err = json.Unmarshal(respBody, out)
	if err != nil {
		return 0, errors.New("the remote API responded with JSON of another type: %w", err, http.StatusBadGateway)
	}
	return resp.StatusCode, nil
}

// forwardedHeaders are the headers of a web call that makeWebRequest passes to the remote API. They must not
// include headers that carry the caller's credentials to this application, such as Cookie or Authorization.
var forwardedHeaders = []string{
	"Accept", "Accept-Language", "Content-Disposition", "Content-Encoding", "Content-Language", "Content-Type",
	"If-Match", "If-Modified-Since", "If-None-Match", "If-Range", "If-Unmodified-Since", "Range",
}

// makeWebRequest forwards a raw web call (its query string, body and forwardedHeaders) and relays the
// response to w as it arrives from the egress proxy, which can have decompressed it. httpx.Copy transfers the body
// buffer without copying its bytes.
func (svc *Service) makeWebRequest(w http.ResponseWriter, r *http.Request, method, rawURL string) (err error) {
	req, err := svc.newRemoteRequest(method, rawURL, r.Body)
	if err != nil {
		return errors.Trace(err)
	}
	req.URL.RawQuery = r.URL.RawQuery
	for _, h := range forwardedHeaders {
		for _, v := range r.Header.Values(h) {
			req.Header.Add(h, v)
		}
	}
	svc.authenticate(req)
	resp, err := httpegressapi.NewClient(svc).Do(r.Context(), req)
	if err != nil {
		return errors.Trace(err)
	}
	defer resp.Body.Close()
	return errors.Trace(httpx.Copy(w, resp))
}
```

`makeWebRequest` does not pass on every header of the incoming request, which can hold the cookies and tokens of the
user of this application. If a web endpoint in the specs takes a header parameter, add its name to `forwardedHeaders`.

The status code is passed through unchanged. Do not add retries, caching, or reshaping; cross-cutting
concerns belong in the caller.

#### Step 6: Select Which Endpoints to Import

Read the candidate endpoints from `myservice/openapispecs.json` (`endpoints[]`; each has `name`, `feature`,
`method`, `route`, `summary`). This is the entry point when Step 1 sent you straight here for an existing
delegator. Large APIs have hundreds of endpoints; import only the curated subset the project needs.

- **Agent-relevant** (default mid-task): select the endpoints the task requires, list them to the user with
  one-line justifications, and proceed. More can be added later from the same specs.
- **Interactive** (default for a bare "import this API"): present the endpoints grouped by route with
  `method`, `name`, `summary` and ask the user to choose. Offer "all" for small APIs.

Skip endpoints already scaffolded (their `// MARKER` comment, keyed by the endpoint name, is in
`myserviceapi/definition.go`); re-import is additive. Record the imported names under a `## Imported Endpoints` heading in the local `CLAUDE.md`.

#### Step 7: Generate the Complex Types

For every type a selected endpoint references via `$ref: 'Name'` in its `params`, `requestBody`, or
`response`, define a Go struct from `types['Name']` in the specs (a `$ref` value is the bare type name and
keys the `types` map directly; nested `$ref`s inside a type schema work the same way). Follow the
`add-function` skill's "Define Complex Types" conventions (one file per type under `myserviceapi/`,
`jsonschema_description:"..."` from the schema's `description`) for the Go mapping, except that each `json` tag is the
schema's property name as it is written, since a name matches its field only exactly, case included. For
`oneOf`/`anyOf`/`allOf` or free-form objects with no `properties`, fall back to `jsontext.Value`, of
`encoding/json/jsontext`, and note the fallback in the type's godoc.

The remote API can tell a zero from a property that is missing, so follow the `required` list of the schema:

- **A required property** has no `omitzero`. With it, a 0, a `false` or a nil list would be left out, and the remote API
  could refuse the request.
- **An optional number or boolean** is a pointer with `omitzero`, so that a caller can send a 0 or a `false`, such as to
  turn a setting off. Where a zero is never a real value, such as in an ID, it is a plain field with `omitzero`.
- **An optional string** is a plain field with `omitzero`, or a pointer with `omitzero` if an empty string means something
  to the remote API, such as to clear a value in a `PATCH`.
- **An optional object** is a pointer with `omitzero`.
- **An optional list or map** is a plain field with `omitzero`, which leaves out a nil and sends an empty one.

```go
// Thing is a thing of the remote API.
type Thing struct {
	Name     string   `json:"name" jsonschema_description:"Name is the name of the thing"`             // Required
	Quantity int      `json:"quantity" jsonschema_description:"Quantity is the number in stock"`       // Required
	Enabled  *bool    `json:"enabled,omitzero" jsonschema_description:"Enabled is whether it is sold"` // Optional
	Note     string   `json:"note,omitzero" jsonschema_description:"Note is a remark"`                 // Optional
	Tags     []string `json:"tags,omitzero" jsonschema_description:"Tags are the labels of the thing"` // Optional
}
```

#### Step 8: Declare the Endpoints in `definition.go`

Declare every selected endpoint in `myserviceapi/definition.go` before generating, so a single genservice
pass in Step 9 scaffolds all their handlers. Do NOT hand-write any `service.go` handler here: genservice
projects each handler's signature and godoc from the declaration, and you fill only the body in Step 10.

Every endpoint's `method` and `route` come from the specs verbatim (already in Microbus `{arg}` syntax). The
endpoint godoc is the specs `summary`/`description` only.

**A `{arg}` must span a whole route segment.** Microbus rejects a route where an argument shares its segment
with literal text (e.g. `/{provider}.json`), failing at subscription time - not at `cmd/genservice` or
`go vet`. When a remote route has this shape, adjust only the Microbus-facing route so each argument is a full
segment, splitting the suffix off: `/specs/{provider}/{api}.json` -> `/specs/{provider}/{api}/api.json`. The
Step 10 handler still builds the original remote URL via `svc.remoteURL(...)`, so delegation stays
byte-transparent; only the route callers use to reach this microservice changes.

**Rename an argument that has the name of a field of the request body.** `cmd/genservice` refuses it. For
`PUT /things/{id}` with a `Thing` that has an `id`, name the path argument after the type, `/things/{thingID}`, in the
route, the In struct and its `json` tag. Do the same in every other route that has the same path, such as
`GET /things/{id}`, whose arguments must be named alike. The remote URL has the value of a path argument and not its name,
so it does not change. For a query argument, the Step 10 handler sends the remote API the name that the spec gives. These
two are the only exceptions to "never rename routes".

**Security.** This microservice injects a stored credential when it calls the remote API. Use `RequiredClaims`
to authorize access to each endpoint that uses it. Choose the port using the Ports table in
`.claude/rules/microbus.md`. A wildcard route can match `:443` and `:444` can be reachable in `LOCAL`.

**Function endpoints** (`feature: function`): follow the `add-function` skill. Append the `define.Function`
var and its In/Out structs. The In struct holds one field per `params` entry (path, query, header alike;
spec name, first letter uppercased for the Go field, camelCase `json` tag) typed from the param's `goType`
when present, else its `schema` mapped per `add-function` conventions; a path-arg field's `json` tag matches
its `{arg}` segment. Make an optional number or boolean a pointer, as in Step 7. The Out struct returns
`httpResponseBody` of the response type plus `httpStatusCode`.
Put per-argument descriptions on the In/Out fields as `jsonschema_description:"..."` tags (from the spec
param/property `description`). The magic Go field names `HTTPRequestBody`, `HTTPResponseBody`,
`HTTPStatusCode` are matched by reflection; renaming them silently disables the magic, and each takes a
`json:"-"` tag (types are bare because `definition.go` is in the `myserviceapi` package):

```go
/*
RemoteFunction does X.
*/
var RemoteFunction = define.Function{ // MARKER: RemoteFunction
	Name: "RemoteFunction",
	Host: Hostname, Method: "GET", Route: "/things/{id}",
	In: RemoteFunctionIn{}, Out: RemoteFunctionOut{},
}

// RemoteFunctionIn are the input arguments of RemoteFunction.
type RemoteFunctionIn struct { // MARKER: RemoteFunction
	ID     int64  `json:"id,omitzero" jsonschema_description:"ID is the thing identifier"`
	Status string `json:"status,omitzero" jsonschema_description:"Status filters the result"`
	Limit  *int   `json:"limit,omitzero" jsonschema_description:"Limit is the most things to return"`
}

// RemoteFunctionOut are the output arguments of RemoteFunction.
type RemoteFunctionOut struct { // MARKER: RemoteFunction
	HTTPResponseBody []Thing `json:"-"`
	HTTPStatusCode   int     `json:"-"`
}
```

For a body-bearing operation (`requestBody` present, e.g. a POST create), the In struct instead carries an
`HTTPRequestBody` field of the body type (`HTTPRequestBody *Thing` with a `json:"-"` tag), alongside any path
or query fields, none of which has the name of a field of the body; the Step 10 handler passes it as the `in`
argument to `makeFunctionRequest`.

**Web endpoints** (`feature: web`): follow the `add-web` skill. Append the `define.Web` var (a raw web
handler has no In/Out structs):

```go
/*
RemoteWeb does X.
*/
var RemoteWeb = define.Web{ // MARKER: RemoteWeb
	Name: "RemoteWeb",
	Host: Hostname, Method: "POST", Route: "/things/{id}/upload",
}
```

#### Step 9: Generate the Boilerplate

From the microservice's directory, run the generator. It regenerates `myserviceapi/client.go`,
`intermediate.go`, `mock.go`, `mock_test.go`, and `manifest.yaml`, and scaffolds a placeholder handler in
`service.go` for every endpoint declared in Step 8 (its signature and godoc projected from `definition.go`,
holding a `// TODO` body).

```shell
go run github.com/microbus-io/fabric/cmd/genservice .
```

Then verify the microservice compiles with `go vet ./...` from the project root.

#### Step 10: Implement the Handler Bodies

For each scaffolded handler in `service.go`, replace only its `// TODO` body with a single delegation call.
Leave the generated signature and godoc as they are: they are the contract from `definition.go`, so if a
signature is wrong, fix `definition.go` and regenerate rather than editing `service.go`.

**Function handlers**: fill with a single `makeFunctionRequest` call. Build the URL with `svc.remoteURL(...)`,
the route with path arguments substituted, and any query parameters. Set a required query parameter always, and an
optional one only if it was given, since the remote API can take `status=` or `limit=0` for a value. Pass
`httpRequestBody` as the `in` argument for a body-bearing operation, or `nil` when there is none, and `nil` for `out`
when there is no typed response:

```go
func (svc *Service) RemoteFunction(ctx context.Context, id int64, status string, limit *int) (httpResponseBody []myserviceapi.Thing, httpStatusCode int, err error) { // MARKER: RemoteFunction
	u, err := url.Parse(svc.remoteURL("/things/" + url.PathEscape(fmt.Sprint(id))))
	if err != nil {
		return nil, 0, errors.Trace(err)
	}
	q := u.Query()
	if status != "" {
		q.Set("status", status)
	}
	if limit != nil {
		q.Set("limit", strconv.Itoa(*limit))
	}
	u.RawQuery = q.Encode()

	httpStatusCode, err = svc.makeFunctionRequest(ctx, "GET", u.String(), nil, &httpResponseBody)
	return httpResponseBody, httpStatusCode, errors.Trace(err)
}
```

**Web handlers**: fill with a single `makeWebRequest` call:

```go
func (svc *Service) RemoteWeb(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: RemoteWeb
	return svc.makeWebRequest(w, r, "POST",
		svc.remoteURL("/things/"+url.PathEscape(r.PathValue("id"))+"/upload"))
}
```

#### Step 11: Wire the HTTP Egress Proxy Into the App

Ensure the HTTP egress proxy is in `main/main.go` (add the import and `app.Add` entry if missing).

Do not write a test for each endpoint: a test of one that only delegates exercises the mock of the egress, and proves
nothing. Test the shared helpers instead, through one function and one web handler, with a mock of the egress. Check
that a function returns the status of an error of the remote API whose body is plain text, with no result and no error,
and that it returns a `502` for a `200` that is not JSON. If a path argument is a string, check that `..` is refused
with a `400` and that the egress is not called. Remove the empty tests that `genservice` added for the other endpoints.

#### Step 12: Housekeeping

Follow the `housekeeping` skill.
