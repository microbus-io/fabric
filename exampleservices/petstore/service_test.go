package petstore

import (
	"context"
	"encoding/json"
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
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := petstoreapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			httpResponseBody, httpStatusCode, err := client.AddPet(ctx, httpRequestBody)
			assert.Expect(
				httpResponseBody, expectedHttpResponseBody,
				httpStatusCode, expectedHttpStatusCode,
				err, nil,
			)
		})
	*/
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
			err = json.NewDecoder(res.Body).Decode(&pet)
			assert.NoError(err)
			assert.Equal("Lavender", pet.Name)
		})
	}
}

func TestPetstore_GetPetById(t *testing.T) { // MARKER: GetPetById
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := petstoreapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			httpResponseBody, httpStatusCode, err := client.GetPetById(ctx, petId)
			assert.Expect(
				httpResponseBody, expectedHttpResponseBody,
				httpStatusCode, expectedHttpStatusCode,
				err, nil,
			)
		})
	*/
}

func TestPetstore_UploadFile(t *testing.T) { // MARKER: UploadFile
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := petstoreapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			res, err := client.UploadFile(ctx, "", nil)
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
			}
		})
	*/
}
