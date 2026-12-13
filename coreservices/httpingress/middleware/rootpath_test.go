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

package middleware

import (
	"net/http"
	"testing"

	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestRootPath_Location(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for location, expected := range map[string]string{
		"":                                  "",
		"/root":                             "/",
		"/root?a=/root":                     "/?a=/root",
		"/root#top":                         "/#top",
		"/root/root":                        "/root/root",
		"/rooted":                           "/rooted",
		"/svc.example/root":                 "/svc.example/root",
		"https://idp.example/root?next=abc": "https://idp.example/root?next=abc",
		"//idp.example/root":                "//idp.example/root",
	} {
		w := httpx.NewResponseRecorder()
		r, _ := http.NewRequest("GET", "/", nil)
		err := RootPath("/root")(func(w http.ResponseWriter, r *http.Request) error {
			assert.Equal("/root", r.URL.Path)
			if location != "" {
				w.Header().Set("Location", location)
				w.WriteHeader(http.StatusFound)
			}
			return nil
		})(w, r)
		assert.NoError(err)
		assert.Equal(expected, w.Header().Get("Location"))
	}
}
