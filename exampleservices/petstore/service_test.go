package petstore

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"regexp"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/httpegress"
	"github.com/microbus-io/fabric/exampleservices/petstore/petstoreapi"
)

var (
	_ context.Context
	_ io.Reader
	_ *http.Request
	_ *regexp.Regexp
	_ *testing.T
	_ jwt.MapClaims
	_ application.Application
	_ connector.Connector
	_ frame.Frame
	_ httpx.BodyReader
	_ pub.Option
	_ sub.Option
	_ *errors.TracedError
	_ *workflow.Flow
	_ testarossa.Asserter
	_ petstoreapi.Client
)

func TestPetstore_AddPet(t *testing.T) { // MARKER: AddPet
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// The remote API assigns an ID to the pet
	egressMock := httpegress.NewMock()
	egressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		req, err := http.ReadRequest(bufio.NewReader(r.Body))
		if err != nil {
			return errors.Trace(err)
		}
		if req.Method != "POST" || req.URL.String() != "https://petstore.test/v3/pet" {
			w.WriteHeader(http.StatusNotFound)
			return nil
		}
		var pet petstoreapi.Pet
		err = json.UnmarshalRead(req.Body, &pet)
		if err != nil {
			return errors.Trace(err)
		}
		pet.ID = 5
		w.Header().Set("Content-Type", "application/json")
		return errors.Trace(json.MarshalWrite(w, pet))
	})

	svc := NewService()
	tester := connector.New("tester.client")
	client := petstoreapi.NewClient(tester)
	app := application.New()
	app.Add(svc, egressMock, tester)
	app.RunInTest(t)
	svc.SetRemoteBaseURL("https://petstore.test/v3/")

	pet, status, err := client.AddPet(ctx, &petstoreapi.Pet{
		Name:      "Lavender",
		PhotoURLs: []string{"https://example.com/lavender.png"},
	})
	assert.Expect(
		pet, &petstoreapi.Pet{
			ID:        5,
			Name:      "Lavender",
			PhotoURLs: []string{"https://example.com/lavender.png"},
		},
		status, http.StatusOK,
		err, nil,
	)
}

func TestPetstore_AddPetPayloadContract(t *testing.T) {
	t.Parallel()
	mock := NewMock().MockAddPet(func(_ context.Context, pet *petstoreapi.Pet) (*petstoreapi.Pet, int, error) {
		if pet == nil {
			return nil, 0, errors.New("missing decoded pet")
		}
		return pet, 0, nil
	})
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(mock, tester)
	app.RunInTest(t)

	url := "https://" + petstoreapi.Hostname + petstoreapi.AddPet.Route
	for _, test := range []struct {
		name, contentType, body string
		status                  int
	}{
		{"JSON", "application/json; charset=utf-8", `{"name":"Lavender"}`, http.StatusOK},
		{"form", "application/x-www-form-urlencoded; charset=utf-8", "name=Lavender", http.StatusOK},
		{"empty JSON", "application/json; charset=utf-8", "", http.StatusBadRequest},
		{"invalid JSON", "application/json; charset=utf-8", `{"name":`, http.StatusBadRequest},
		{"invalid form", "application/x-www-form-urlencoded; charset=utf-8", "name=%", http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert := testarossa.For(t)
			res, err := tester.Request(
				t.Context(), pub.POST(url), pub.Body(test.body), pub.ContentType(test.contentType),
			)
			if test.status == http.StatusBadRequest {
				assert.Equal(test.status, errors.StatusCode(err))
				return
			}
			if !assert.NoError(err) {
				return
			}
			defer res.Body.Close()
			assert.Equal(test.status, res.StatusCode)
			var pet petstoreapi.Pet
			err = json.UnmarshalRead(res.Body, &pet)
			assert.NoError(err)
			assert.Equal("Lavender", pet.Name)
		})
	}
}

func TestPetstore_GetPetById(t *testing.T) { // MARKER: GetPetById
	t.Parallel()
	ctx := t.Context()

	// The status that the remote API responds with depends on the ID of the pet
	egressMock := httpegress.NewMock()
	egressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		req, err := http.ReadRequest(bufio.NewReader(r.Body))
		if err != nil {
			return errors.Trace(err)
		}
		switch req.URL.Path {
		case "/v3/pet/200":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"id":200,"name":"Lavender"}`))
		case "/v3/pet/502":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html>Sign in</html>"))
		case "/v3/pet/204":
			w.WriteHeader(http.StatusNoContent)
		case "/v3/pet/400":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"code":400,"type":"error","message":"Invalid ID supplied"}`))
		default:
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte("Pet not found"))
		}
		return nil
	})

	svc := NewService()
	tester := connector.New("tester.client")
	client := petstoreapi.NewClient(tester)
	app := application.New()
	app.Add(svc, egressMock, tester)
	app.RunInTest(t)
	svc.SetRemoteBaseURL("https://petstore.test/v3")

	for _, tc := range []struct {
		status int
		pet    *petstoreapi.Pet
	}{
		{http.StatusOK, &petstoreapi.Pet{ID: 200, Name: "Lavender", PhotoURLs: []string{}}},
		{http.StatusNoContent, nil},
		{http.StatusBadRequest, nil},
		{http.StatusNotFound, nil},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			assert := testarossa.For(t)
			pet, status, err := client.GetPetById(ctx, int64(tc.status))
			assert.Expect(
				pet, tc.pet,
				status, tc.status,
				err, nil,
			)
		})
	}

	t.Run("not_json", func(t *testing.T) {
		assert := testarossa.For(t)
		_, _, err := client.GetPetById(ctx, 502)
		assert.Equal(http.StatusBadGateway, errors.StatusCode(err))
	})
}

func TestPetstore_UploadFile(t *testing.T) { // MARKER: UploadFile
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	var received *http.Request
	var body []byte
	egressMock := httpegress.NewMock()
	egressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		received, err = http.ReadRequest(bufio.NewReader(r.Body))
		if err != nil {
			return errors.Trace(err)
		}
		body, err = io.ReadAll(received.Body)
		return errors.Trace(err)
	})

	svc := NewService()
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, egressMock, tester)
	app.RunInTest(t)
	svc.SetBearerToken("remote-token")

	// The remote API gets the content and its credential, but not the credentials of the caller
	_, err := tester.Request(ctx,
		pub.POST("https://"+petstoreapi.Hostname+"/pet/5/uploadImage?additionalMetadata=x"),
		pub.Body([]byte("image")),
		pub.Header("Content-Type", "application/octet-stream"),
		pub.Header("Accept", "application/json"),
		pub.Header("Cookie", "session=caller"),
		pub.Header("Authorization", "Bearer caller"),
		pub.Actor(jwt.MapClaims{"sub": "caller"}),
	)
	if assert.NoError(err) {
		assert.Expect(
			received.URL.Query().Get("additionalMetadata"), "x",
			string(body), "image",
			received.Header.Get("Content-Type"), "application/octet-stream",
			received.Header.Get("Accept"), "application/json",
			received.Header.Get("Authorization"), "Bearer remote-token",
			received.Header.Get("Cookie"), "",
			received.Header.Get("Microbus-Actor"), "",
		)
	}

	// A path argument cannot lead to another operation of the remote API
	for _, petID := range []string{"..", ".", "%2e%2e"} {
		received = nil
		_, err = tester.Request(ctx, pub.POST("https://"+petstoreapi.Hostname+"/pet/"+petID+"/uploadImage"))
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		assert.Nil(received)
	}
}
