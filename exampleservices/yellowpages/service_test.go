/*
Copyright (c) 2023-2026 Microbus LLC and various contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package yellowpages

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/configurator"
	"github.com/microbus-io/fabric/service"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/exampleservices/yellowpages/yellowpagesapi"
)

var personSeq atomic.Int64

// newPerson returns a valid person with a unique email.
func newPerson() *yellowpagesapi.Person {
	n := personSeq.Add(1)
	return &yellowpagesapi.Person{
		FirstName: "Harry",
		LastName:  "Potter",
		Email:     fmt.Sprintf("person%d@hogwarts.edu", n),
		Birthday:  time.Date(1980, 7, 31, 0, 0, 0, 0, time.UTC),
	}
}

// startApp runs the microservice under test in its own app, with its own testing database, and returns a client.
func startApp(t *testing.T) yellowpagesapi.Client {
	svc := NewService()
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(
		svc,
		tester,
	)
	app.RunInTest(t)
	return yellowpagesapi.NewClient(tester)
}

// submitDemo submits the form of the demo page and returns the page that shows the outcome.
func submitDemo(t *testing.T, client yellowpagesapi.Client, method string, path string, body string) string {
	assert := testarossa.For(t)
	form := url.Values{"method": {method}, "path": {path}, "body": {body}}
	res, err := client.Demo(t.Context(), "POST", "?"+form.Encode(), nil)
	if !assert.NoError(err) {
		return ""
	}
	page, err := io.ReadAll(res.Body)
	assert.NoError(err)
	return string(page)
}

func TestYellowPages_Create(t *testing.T) { // MARKER: Create
	t.Parallel()
	ctx := t.Context()
	client := startApp(t)

	t.Run("create_and_load", func(t *testing.T) {
		assert := testarossa.For(t)
		person := newPerson()
		key, err := client.Create(ctx, person)
		if !assert.NoError(err) || !assert.True(key > 0) {
			return
		}
		loaded, found, err := client.Load(ctx, key)
		if assert.NoError(err) && assert.True(found) {
			assert.Expect(
				loaded.Key, key,
				loaded.FirstName, person.FirstName,
				loaded.LastName, person.LastName,
				loaded.Email, person.Email,
			)
			assert.True(loaded.Birthday.Equal(person.Birthday))
			assert.False(loaded.CreatedAt.IsZero())
			assert.False(loaded.UpdatedAt.IsZero())
		}
	})

	t.Run("no_birthday", func(t *testing.T) {
		assert := testarossa.For(t)
		person := newPerson()
		person.Birthday = time.Time{}
		key, err := client.Create(ctx, person)
		if assert.NoError(err) {
			loaded, _, err := client.Load(ctx, key)
			if assert.NoError(err) {
				assert.True(loaded.Birthday.IsZero())
			}
		}
	})

	t.Run("invalid_person", func(t *testing.T) {
		assert := testarossa.For(t)
		person := newPerson()
		person.Birthday = time.Now().Add(24 * time.Hour)
		_, err := client.Create(ctx, person)
		assert.Expect(errorStatus(err), http.StatusBadRequest)

		_, err = client.Create(ctx, nil)
		assert.Expect(errorStatus(err), http.StatusBadRequest)
	})

	t.Run("text_fields", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			field  func(person *yellowpagesapi.Person) *string
			maxLen int
		}{
			{"first_name", func(person *yellowpagesapi.Person) *string { return &person.FirstName }, 64},
			{"last_name", func(person *yellowpagesapi.Person) *string { return &person.LastName }, 64},
			{"email", func(person *yellowpagesapi.Person) *string { return &person.Email }, 256},
		} {
			t.Run(tc.name, func(t *testing.T) {
				assert := testarossa.For(t)

				person := newPerson()
				longest := strings.Repeat("x", tc.maxLen)
				*tc.field(person) = " " + longest + " "
				key, err := client.Create(ctx, person)
				if assert.NoError(err) {
					loaded, _, err := client.Load(ctx, key)
					if assert.NoError(err) {
						assert.Equal(longest, *tc.field(loaded))
					}
				}

				for _, invalid := range []string{"", " ", longest + "x"} {
					person := newPerson()
					*tc.field(person) = invalid
					_, err := client.Create(ctx, person)
					assert.Expect(errorStatus(err), http.StatusBadRequest)
				}
			})
		}
	})

	t.Run("duplicate_email", func(t *testing.T) {
		assert := testarossa.For(t)
		person := newPerson()
		key, err := client.Create(ctx, person)
		assert.NoError(err)
		person.Key = key // Ignored on creation
		_, err = client.Create(ctx, person)
		assert.Expect(errorStatus(err), http.StatusConflict)
	})
}

func TestYellowPages_Load(t *testing.T) { // MARKER: Load
	t.Parallel()
	ctx := t.Context()
	client := startApp(t)

	t.Run("not_found", func(t *testing.T) {
		assert := testarossa.For(t)
		person, found, err := client.Load(ctx, 999999)
		assert.Expect(
			person, (*yellowpagesapi.Person)(nil),
			found, false,
			err, nil,
		)
	})
}

func TestYellowPages_Store(t *testing.T) { // MARKER: Store
	t.Parallel()
	ctx := t.Context()
	client := startApp(t)

	t.Run("store_existing", func(t *testing.T) {
		assert := testarossa.For(t)
		key, err := client.Create(ctx, newPerson())
		if !assert.NoError(err) {
			return
		}
		created, _, err := client.Load(ctx, key)
		assert.NoError(err)
		otherKey, err := client.Create(ctx, newPerson())
		assert.NoError(err)
		other, _, err := client.Load(ctx, otherKey)
		assert.NoError(err)

		time.Sleep(5 * time.Millisecond) // Times are stored in whole milliseconds
		person := newPerson()
		person.Key = key
		person.FirstName = "Hermione"
		person.LastName = "Granger"
		person.Birthday = time.Date(1979, 9, 19, 0, 0, 0, 0, time.UTC)
		stored, err := client.Store(ctx, person)
		if assert.NoError(err) && assert.True(stored) {
			loaded, _, err := client.Load(ctx, key)
			if assert.NoError(err) {
				assert.Expect(
					loaded.FirstName, person.FirstName,
					loaded.LastName, person.LastName,
					loaded.Email, person.Email,
				)
				assert.True(loaded.Birthday.Equal(person.Birthday))
				assert.True(loaded.CreatedAt.Equal(created.CreatedAt))
				assert.True(loaded.UpdatedAt.After(created.UpdatedAt))
			}
			loaded, _, err = client.Load(ctx, otherKey)
			assert.Expect(loaded, other, err, nil)
		}
		// Storing the same values again still finds the person
		stored, err = client.Store(ctx, person)
		assert.Expect(stored, true, err, nil)
	})

	t.Run("nil_person", func(t *testing.T) {
		assert := testarossa.For(t)

		_, err := client.Store(ctx, nil)
		assert.Expect(errorStatus(err), http.StatusBadRequest)
	})

	t.Run("store_missing", func(t *testing.T) {
		assert := testarossa.For(t)
		person := newPerson()
		person.Key = 999999
		stored, err := client.Store(ctx, person)
		assert.Expect(stored, false, err, nil)
	})

	t.Run("duplicate_email", func(t *testing.T) {
		assert := testarossa.For(t)

		other := newPerson()
		_, err := client.Create(ctx, other)
		assert.NoError(err)
		person := newPerson()
		person.Key, err = client.Create(ctx, person)
		assert.NoError(err)

		person.Email = other.Email
		_, err = client.Store(ctx, person)
		assert.Expect(errorStatus(err), http.StatusConflict)
	})
}

func TestYellowPages_Delete(t *testing.T) { // MARKER: Delete
	t.Parallel()
	ctx := t.Context()
	client := startApp(t)

	t.Run("delete_once", func(t *testing.T) {
		assert := testarossa.For(t)
		key, err := client.Create(ctx, newPerson())
		if !assert.NoError(err) {
			return
		}
		otherKey, err := client.Create(ctx, newPerson())
		if !assert.NoError(err) {
			return
		}
		deleted, err := client.Delete(ctx, key)
		assert.Expect(deleted, true, err, nil)
		deleted, err = client.Delete(ctx, key)
		assert.Expect(deleted, false, err, nil)
		_, found, err := client.Load(ctx, key)
		assert.Expect(found, false, err, nil)
		_, found, err = client.Load(ctx, otherKey)
		assert.Expect(found, true, err, nil)
	})
}

func TestYellowPages_List(t *testing.T) { // MARKER: List
	t.Parallel()
	ctx := t.Context()
	client := startApp(t)

	var keys []int
	for i := range 5 {
		person := newPerson()
		person.LastName = fmt.Sprintf("Family%d", i%2)
		key, err := client.Create(ctx, person)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}

	t.Run("all_in_key_order", func(t *testing.T) {
		assert := testarossa.For(t)
		persons, err := client.List(ctx, yellowpagesapi.Query{})
		if assert.NoError(err) && assert.Expect(len(persons), 5) {
			for i, p := range persons {
				assert.Expect(p.Key, keys[i])
			}
		}
	})

	t.Run("filter", func(t *testing.T) {
		assert := testarossa.For(t)
		persons, err := client.List(ctx, yellowpagesapi.Query{LastName: "Family0"})
		if assert.NoError(err) {
			assert.Expect(len(persons), 3)
		}
		persons, err = client.List(ctx, yellowpagesapi.Query{LastName: "Family1", FirstName: "Nobody"})
		if assert.NoError(err) {
			assert.Expect(len(persons), 0)
		}
	})

	t.Run("pages", func(t *testing.T) {
		assert := testarossa.For(t)
		persons, err := client.List(ctx, yellowpagesapi.Query{Limit: 2, Offset: 2})
		if assert.NoError(err) && assert.Expect(len(persons), 2) {
			assert.Expect(persons[0].Key, keys[2], persons[1].Key, keys[3])
		}
	})

	t.Run("invalid_page", func(t *testing.T) {
		assert := testarossa.For(t)

		for _, query := range []yellowpagesapi.Query{{Limit: 1001}, {Limit: -1}, {Offset: -1}} {
			_, err := client.List(ctx, query)
			assert.Expect(errorStatus(err), http.StatusBadRequest)
		}
	})

	t.Run("default_limit", func(t *testing.T) {
		assert := testarossa.For(t)

		for range 101 - len(keys) {
			_, err := client.Create(ctx, newPerson())
			if !assert.NoError(err) {
				return
			}
		}
		persons, err := client.List(ctx, yellowpagesapi.Query{})
		assert.Expect(len(persons), 100, err, nil)
	})
}

func TestYellowPages_CreateREST(t *testing.T) { // MARKER: CreateREST
	t.Parallel()
	ctx := t.Context()
	client := startApp(t)

	t.Run("created", func(t *testing.T) {
		assert := testarossa.For(t)
		key, status, err := client.CreateREST(ctx, newPerson())
		if assert.NoError(err) {
			assert.Expect(status, http.StatusCreated)
			assert.True(key > 0)
		}
	})

	t.Run("duplicate_email", func(t *testing.T) {
		assert := testarossa.For(t)

		person := newPerson()
		_, _, err := client.CreateREST(ctx, person)
		assert.NoError(err)
		_, _, err = client.CreateREST(ctx, person)
		assert.Expect(errorStatus(err), http.StatusConflict)
	})
}

func TestYellowPages_LoadREST(t *testing.T) { // MARKER: LoadREST
	t.Parallel()
	ctx := t.Context()
	client := startApp(t)

	t.Run("found_and_not_found", func(t *testing.T) {
		assert := testarossa.For(t)
		person := newPerson()
		key, err := client.Create(ctx, person)
		if !assert.NoError(err) {
			return
		}
		loaded, status, err := client.LoadREST(ctx, key)
		if assert.NoError(err) && assert.Expect(status, http.StatusOK) {
			assert.Expect(loaded.Email, person.Email)
		}
		_, status, err = client.LoadREST(ctx, 999999)
		assert.Expect(status, http.StatusNotFound, err, nil)
	})
}

func TestYellowPages_StoreREST(t *testing.T) { // MARKER: StoreREST
	t.Parallel()
	ctx := t.Context()
	client := startApp(t)

	t.Run("stored_and_not_found", func(t *testing.T) {
		assert := testarossa.For(t)
		person := newPerson()
		key, err := client.Create(ctx, person)
		if !assert.NoError(err) {
			return
		}
		person.LastName = "Granger"
		status, err := client.StoreREST(ctx, key, person)
		assert.Expect(status, http.StatusNoContent, err, nil)
		loaded, _, err := client.Load(ctx, key)
		if assert.NoError(err) {
			assert.Expect(loaded.LastName, "Granger")
		}
		status, err = client.StoreREST(ctx, 999999, newPerson())
		assert.Expect(status, http.StatusNotFound, err, nil)
	})

	t.Run("nil_person", func(t *testing.T) {
		assert := testarossa.For(t)

		_, err := client.StoreREST(ctx, 1, nil)
		assert.Expect(errorStatus(err), http.StatusBadRequest)
	})

	t.Run("duplicate_email", func(t *testing.T) {
		assert := testarossa.For(t)

		other := newPerson()
		_, err := client.Create(ctx, other)
		assert.NoError(err)
		person := newPerson()
		key, err := client.Create(ctx, person)
		assert.NoError(err)

		person.Email = other.Email
		_, err = client.StoreREST(ctx, key, person)
		assert.Expect(errorStatus(err), http.StatusConflict)
	})
}

func TestYellowPages_DeleteREST(t *testing.T) { // MARKER: DeleteREST
	t.Parallel()
	ctx := t.Context()
	client := startApp(t)

	t.Run("deleted_then_not_found", func(t *testing.T) {
		assert := testarossa.For(t)
		key, err := client.Create(ctx, newPerson())
		if !assert.NoError(err) {
			return
		}
		status, err := client.DeleteREST(ctx, key)
		assert.Expect(status, http.StatusNoContent, err, nil)
		status, err = client.DeleteREST(ctx, key)
		assert.Expect(status, http.StatusNotFound, err, nil)
	})
}

func TestYellowPages_ListREST(t *testing.T) { // MARKER: ListREST
	t.Parallel()
	ctx := t.Context()
	client := startApp(t)

	t.Run("by_email", func(t *testing.T) {
		assert := testarossa.For(t)
		person := newPerson()
		_, err := client.Create(ctx, person)
		if !assert.NoError(err) {
			return
		}
		_, err = client.Create(ctx, newPerson())
		if !assert.NoError(err) {
			return
		}
		persons, status, err := client.ListREST(ctx, yellowpagesapi.Query{Email: person.Email})
		if assert.NoError(err) && assert.Expect(status, http.StatusOK, len(persons), 1) {
			assert.Expect(persons[0].Email, person.Email)
		}
	})

	t.Run("query_string", func(t *testing.T) {
		assert := testarossa.For(t)
		person := newPerson()
		_, err := client.Create(ctx, person)
		if !assert.NoError(err) {
			return
		}
		other := newPerson()
		_, err = client.Create(ctx, other)
		if !assert.NoError(err) {
			return
		}
		// The filter in a query argument, submitted through the demo page as its "GET by email" link does
		form := url.Values{"method": {"GET"}, "path": {"/persons?q.email=" + person.Email}}
		res, err := client.Demo(ctx, "POST", "?"+form.Encode(), nil)
		if assert.NoError(err) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(string(body), ">200<")
				assert.Contains(string(body), person.Email)
				assert.NotContains(string(body), other.Email)
			}
		}
	})

	t.Run("no_match_is_empty_array", func(t *testing.T) {
		assert := testarossa.For(t)
		persons, status, err := client.ListREST(ctx, yellowpagesapi.Query{Email: "nobody@hogwarts.edu"})
		assert.Expect(len(persons), 0, status, http.StatusOK, err, nil)

		// The client reads null as an empty list too, so look at the response itself
		page := submitDemo(t, client, "GET", "/persons?q.email=nobody@hogwarts.edu", "")
		assert.Contains(page, "<pre>[]")
	})
}

func TestYellowPages_Demo(t *testing.T) { // MARKER: Demo
	t.Parallel()
	ctx := t.Context()
	client := startApp(t)

	t.Run("renders_page", func(t *testing.T) {
		assert := testarossa.For(t)
		res, err := client.Demo(ctx, "GET", "?method=GET&path=/persons", nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(string(body), "Yellow Pages")
			}
		}
	})

	t.Run("submits_request", func(t *testing.T) {
		assert := testarossa.For(t)
		form := url.Values{
			"method": {"POST"},
			"path":   {"/persons"},
			"body":   {`{"firstName":"Ron","lastName":"Weasley","email":"ron@hogwarts.edu"}`},
		}
		res, err := client.Demo(ctx, "POST", "?"+form.Encode(), nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(string(body), "201")
			}
		}
	})

	t.Run("submits_body_of_put", func(t *testing.T) {
		assert := testarossa.For(t)

		key, err := client.Create(ctx, newPerson())
		if !assert.NoError(err) {
			return
		}
		body := `{"firstName":"Ginny","lastName":"Weasley","email":"ginny@hogwarts.edu"}`
		page := submitDemo(t, client, "PUT", fmt.Sprintf("/persons/%d", key), body)
		assert.Contains(page, ">204<")
		loaded, _, err := client.Load(ctx, key)
		if assert.NoError(err) {
			assert.Expect(loaded.FirstName, "Ginny")
		}
	})

	t.Run("path_required", func(t *testing.T) {
		assert := testarossa.For(t)

		form := url.Values{"method": {"GET"}, "path": {""}}
		_, err := client.Demo(ctx, "POST", "?"+form.Encode(), nil)
		if assert.Expect(errorStatus(err), http.StatusBadRequest) {
			assert.Contains(err.Error(), "path")
		}
	})
}

// TestYellowPages_WriteFails checks that a write that fails for another reason than the email is not a 409.
func TestYellowPages_WriteFails(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)
	client := yellowpagesapi.NewClient(tester)

	_, err := svc.db.ExecContext(ctx, "DROP TABLE persons")
	assert.NoError(err)
	_, err = client.Create(ctx, newPerson())
	assert.Equal(http.StatusInternalServerError, errorStatus(err))
	_, err = client.Store(ctx, newPerson())
	assert.Equal(http.StatusInternalServerError, errorStatus(err))
}

// TestYellowPages_DemoErrors checks how much of an error the demo page shows in each deployment.
func TestYellowPages_DemoErrors(t *testing.T) { // MARKER: Demo
	t.Parallel()
	ctx := t.Context()

	for _, deployment := range []string{connector.LOCAL, connector.LAB} {
		t.Run(deployment, func(t *testing.T) {
			assert := testarossa.For(t)

			// The app is not run with RunInTest, which sets the deployment to TESTING
			dataSourceName := "file:" + filepath.Join(t.TempDir(), "test.sqlite")
			configuratorMock := configurator.NewMock()
			configuratorMock.MockValues(func(ctx context.Context, names []string) (values map[string]string, err error) {
				return map[string]string{yellowpagesapi.SQLDataSourceName.Name: dataSourceName}, nil
			})
			svc := NewService()
			tester := connector.New("tester.client")
			app := application.New()
			app.Add(configuratorMock)
			app.Add(svc, tester)
			plane := rand.Text()
			for _, s := range []service.Service{configuratorMock, svc, tester} {
				s.SetPlane(plane)
				s.SetDeployment(deployment)
			}
			configuratorMock.SetDeployment(connector.TESTING) // A mock does not start in LAB
			if !assert.NoError(app.Startup(ctx)) {
				return
			}
			defer app.Shutdown(ctx)
			client := yellowpagesapi.NewClient(tester)
			details := deployment == connector.LOCAL

			// A 4xx always tells what is wrong with the request
			page := submitDemo(t, client, "POST", "/persons", `{"firstName":"Ron","email":"ron@hogwarts.edu"}`)
			assert.Contains(page, ">400<")
			assert.Contains(page, "LastName")
			assert.Equal(details, strings.Contains(page, ".go:"))

			_, err := svc.db.ExecContext(ctx, "DROP TABLE persons")
			assert.NoError(err)
			page = submitDemo(t, client, "GET", "/persons", "")
			assert.Contains(page, ">500<")
			assert.Equal(details, strings.Contains(page, "no such table"))
			assert.Equal(details, strings.Contains(page, ".go:"))
			assert.Equal(!details, strings.Contains(page, "Internal Server Error"))
		})
	}

	t.Run(connector.PROD, func(t *testing.T) {
		assert := testarossa.For(t)

		// Not started, since a microservice refuses to start in PROD over NATS without TLS
		svc := NewService()
		svc.SetDeployment(connector.PROD)
		assert.Equal("last name is required", svc.errorDetails(errors.New("last name is required", http.StatusBadRequest)))
		assert.Equal("Internal Server Error", svc.errorDetails(errors.New("no such table")))
	})
}

// errorStatus returns the HTTP status code of err, or 0 for no error.
func errorStatus(err error) int {
	if err == nil {
		return 0
	}
	return errors.StatusCode(err)
}
