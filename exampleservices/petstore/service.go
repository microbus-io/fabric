package petstore

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"

	"github.com/microbus-io/fabric/coreservices/httpegress/httpegressapi"
	"github.com/microbus-io/fabric/exampleservices/petstore/petstoreapi"
	"github.com/microbus-io/fabric/httpx"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ *workflow.Flow
	_ petstoreapi.Client
)

/*
Service implements the petstore.example microservice, which delegates to the Swagger Petstore API.

This is a sample Pet Store Server based on the OpenAPI 3.0 specification. You can find out more about Swagger at
https://swagger.io. In the third iteration of the pet store, we've switched to the design first approach!
You can now help us improve the API whether it's by making changes to the definition itself or to the code.
That way, with time, we can improve the API in general, and expose some of the new features in OAS3.

Some useful links:
  - The Pet Store repository: https://github.com/swagger-api/swagger-petstore
  - The source API definition for the Pet Store:
    https://github.com/swagger-api/swagger-petstore/blob/master/src/main/resources/openapi.yaml
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	if svc.Deployment() != connector.LOCAL && svc.Deployment() != connector.TESTING {
		return errors.New("this example runs only in LOCAL deployment", "deployment", svc.Deployment())
	}
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

/*
AddPet adds a new pet to the store.
*/
func (svc *Service) AddPet(ctx context.Context, httpRequestBody *petstoreapi.Pet) (httpResponseBody *petstoreapi.Pet, httpStatusCode int, err error) { // MARKER: AddPet
	httpStatusCode, err = svc.makeFunctionRequest(ctx, "POST", svc.remoteURL("/pet"), httpRequestBody, &httpResponseBody)
	return httpResponseBody, httpStatusCode, errors.Trace(err)
}

/*
GetPetById returns a single pet, found by its ID.
*/
func (svc *Service) GetPetById(ctx context.Context, petId int64) (httpResponseBody *petstoreapi.Pet, httpStatusCode int, err error) { // MARKER: GetPetById
	u, err := url.Parse(svc.remoteURL("/pet/" + url.PathEscape(fmt.Sprint(petId))))
	if err != nil {
		return nil, 0, errors.Trace(err)
	}
	httpStatusCode, err = svc.makeFunctionRequest(ctx, "GET", u.String(), nil, &httpResponseBody)
	return httpResponseBody, httpStatusCode, errors.Trace(err)
}

/*
UploadFile uploads an image of the pet. Send the image as the body of the request, with the content type
application/octet-stream. The response is an ApiResponse in JSON.
*/
func (svc *Service) UploadFile(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: UploadFile
	u := svc.remoteURL("/pet/" + url.PathEscape(r.PathValue("petId")) + "/uploadImage")
	return svc.makeWebRequest(w, r, "POST", u)
}

// remoteURL joins the configured base with an operation path, tolerating a configured base that
// has (or lacks) a trailing slash. path must start with "/".
func (svc *Service) remoteURL(path string) string {
	return strings.TrimRight(svc.RemoteBaseURL(), "/") + path
}

// authenticate injects the remote credential per the specs remote.security.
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
