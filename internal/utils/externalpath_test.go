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

package utils

import (
	"testing"

	"github.com/microbus-io/testarossa"
)

func TestUtils_NormalizeExternalPath(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for path, expected := range map[string]string{
		"":                            "",
		"/":                           "/",
		"//x":                         "//x",
		"x/Y":                         "x/Y",
		"*.PHP":                       "*.PHP",
		"/svc.example/Path":           "/svc.example/Path",
		"/Svc.Example/Path:443/":      "/svc.example/Path:443/",
		"/Svc.Example:443/Path":       "/svc.example/Path",
		"/svc.example:443":            "/svc.example",
		"/svc.example:/Path":          "/svc.example/Path",
		"/svc.example:8443/Path":      "/svc.example:8443/Path",
		"/svc.example:0443/Path":      "/svc.example:0443/Path",
		"/svc.example%2fSecret/Other": "/svc.example%2fsecret/Other",
	} {
		assert.Equal(expected, NormalizeExternalPath(path), path)
	}
}
