/*
Copyright (c) 2023-2025 Microbus LLC and various contributors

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

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestDefaultFavIcon_OnlyIfNotFound(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, tc := range []struct {
		path       string
		statusCode int
		icon       bool
	}{
		{"/favicon.ico", http.StatusNotFound, true},
		{"/favicon.ico", http.StatusInternalServerError, false},
		{"/other.ico", http.StatusNotFound, false},
	} {
		w := httpx.NewResponseRecorder()
		r, _ := http.NewRequest("GET", "http://app.example"+tc.path, nil)
		err := DefaultFavIcon()(func(w http.ResponseWriter, r *http.Request) error {
			return errors.New("failed", tc.statusCode)
		})(w, r)
		if tc.icon {
			assert.NoError(err)
			assert.Equal("image/x-icon", w.Header().Get("Content-Type"))
		} else {
			assert.Equal(tc.statusCode, errors.StatusCode(err))
			assert.Zero(w.ContentLength())
		}
	}
}
