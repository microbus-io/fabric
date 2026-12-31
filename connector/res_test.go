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

package connector

import (
	"bytes"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

func TestConnector_ReadResFile(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Create the microservices
	con := New("read.res.file.connector")
	con.SetResFSDir("testdata")

	assert.Equal("<html>{{ . }}</html>\n", string(con.MustReadResFile("res.txt")))
	assert.Equal("<html>{{ . }}</html>\n", con.MustReadResTextFile("res.txt"))

	err := errors.CatchPanic(func() error {
		con.MustReadResFile("nothing.txt")
		assert.False(true, "Should panic")
		return nil
	})
	assert.Error(err)
	err = errors.CatchPanic(func() error {
		con.MustReadResTextFile("nothing.txt")
		assert.False(true, "Should panic")
		return nil
	})
	assert.Error(err)

	var buf bytes.Buffer
	err = con.WriteResTemplate(&buf, "res.txt", "<body></body>")
	assert.NoError(err)
	assert.Equal("<html><body></body></html>\n", buf.String())

	buf.Reset()
	err = con.WriteResTemplate(&buf, "res.html", "<body></body>")
	assert.NoError(err)
	assert.Equal("<html>"+html.EscapeString("<body></body>")+"</html>\n", buf.String())
}

func TestConnector_LoadResString(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.load.res.string.connector")

	beta := New("beta.load.res.string.connector")
	beta.Subscribe("Localized",
		func(w http.ResponseWriter, r *http.Request) error {
			s, _ := beta.LoadResString(r.Context(), "Hello")
			w.Write([]byte(s))
			return nil
		},
		sub.At("GET", "localized"),
		sub.Web(),
	)
	beta.SetResFSDir("testdata")

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// Send message and validate the correct language
	testCases := []string{
		"", "Hello",
		"en", "Hello",
		"en-CA", "Hello",
		"en-AU", "G'day",
		"fr;q=0.9", "Hello",
		"it", "Ciao",
		"en;q=0.8, it", "Ciao",
		"en;q=0.8, en-AU;q=0.85", "G'day",
	}
	for i := 0; i < len(testCases); i += 2 {
		response, err := alpha.Request(ctx, pub.GET("https://beta.load.res.string.connector/localized"), pub.Header("Accept-Language", testCases[i]))
		if assert.NoError(err) {
			body, err := io.ReadAll(response.Body)
			if assert.NoError(err) {
				assert.Equal(testCases[i+1], string(body))
			}
		}
	}
}

func TestConnector_LoadResStrings(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	con := New("load.res.strings.connector")
	con.SetResFSDir("testdata")

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	textMap, err := con.LoadResStrings(ctx)
	assert.NoError(err)
	assert.Contains(textMap, "Hello")
	assert.Equal("Hello", textMap["Hello"])
}

// TestConnector_ServeResFileETag checks that the entity tag of a resource file is a quoted string, as HTTP requires,
// and that a request that names it in any of the valid ways gets a 304.
func TestConnector_ServeResFileETag(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("serve.res.file.etag.connector")
	con.SetResFSDir("testdata")
	method := "GET"
	serve := func(ifNoneMatch ...string) *http.Response {
		r := httptest.NewRequest(method, "/", nil)
		for _, v := range ifNoneMatch {
			r.Header.Add("If-None-Match", v)
		}
		w := httptest.NewRecorder()
		err := con.ServeResFile("res.txt", w, r)
		assert.NoError(err)
		return w.Result()
	}

	res := serve()
	assert.Equal(http.StatusOK, res.StatusCode)
	eTag := res.Header.Get("ETag")
	assert.True(regexp.MustCompile(`^"[0-9a-f]{64}"$`).MatchString(eTag), eTag)

	assert.Equal(http.StatusNotModified, serve(eTag).StatusCode)
	assert.Equal(http.StatusNotModified, serve("W/"+eTag).StatusCode)
	assert.Equal(http.StatusNotModified, serve(`"other", `+eTag).StatusCode)
	assert.Equal(http.StatusNotModified, serve(`"other"`, eTag).StatusCode)
	assert.Equal(http.StatusNotModified, serve("*").StatusCode)
	assert.Equal(http.StatusOK, serve(`"other"`).StatusCode)
	assert.Equal(http.StatusOK, serve(`"other, *, tag"`).StatusCode)
	assert.Equal(http.StatusOK, serve("").StatusCode)

	// Only a request that reads is told to use what it has
	method = "HEAD"
	assert.Equal(http.StatusNotModified, serve(eTag).StatusCode)
	method = "POST"
	assert.Equal(http.StatusPreconditionFailed, serve(eTag).StatusCode)
	assert.Equal(http.StatusOK, serve(`"other"`).StatusCode)
}
