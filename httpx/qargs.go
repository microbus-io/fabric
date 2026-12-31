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

package httpx

import (
	"fmt"
	"net/url"

	"github.com/microbus-io/fabric/internal/utils"
)

// Ensure interface
var _ = fmt.Stringer(QArgs{})

/*
QArgs builds the arguments of a URL query, for the common case where each key has a single value. A value that is not a
string is converted with its MarshalText or String method, or else formatted as fmt.Sprint does. Keys are case-sensitive.

	u := "https://example.com/path?" + httpx.QArgs{
		"hello":  "World",
		"number": 6,
		"id":     key,
	}.Encode()
*/
type QArgs map[string]any

// URLValues returns the arguments as [url.Values].
func (q QArgs) URLValues() url.Values {
	vals := url.Values{}
	for k, v := range q {
		vals[k] = []string{
			utils.AnyToString(v),
		}
	}
	return vals
}

// Encode returns the arguments in URL-encoded form, such as "bar=baz&foo=quux", sorted by key.
func (q QArgs) Encode() string {
	return q.URLValues().Encode()
}

// String returns the arguments in URL-encoded form, as [QArgs.Encode] does.
func (q QArgs) String() string {
	return q.URLValues().Encode()
}
