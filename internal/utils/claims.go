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

package utils

import (
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"math"
	"net/http"

	"github.com/microbus-io/errors"
)

// NormalizeClaims returns the claims of a token as those who read the token decode them from JSON: all numbers are of type
// float64, for one. It returns an error with status 400 if the claims are not an object, or if one of them holds a number of
// magnitude 2^53 or more, which a reader might round. Claims that cannot be encoded as JSON are an error with status 500.
// Nil claims are an empty object. The claims that are passed in are not modified.
func NormalizeClaims(claims any) (normalized map[string]any, err error) {
	b, err := json.Marshal(claims, jsonv1.FormatDurationAsNano(true))
	if err != nil {
		return nil, errors.Trace(err)
	}
	err = json.Unmarshal(b, &normalized)
	if err != nil {
		return nil, errors.New("claims must be a JSON object", http.StatusBadRequest)
	}
	if normalized == nil {
		normalized = map[string]any{}
	}
	for name, value := range normalized {
		if holdsRoundedNumber(value) {
			return nil, errors.New("claim '%s' holds a number of magnitude 2^53 or more, which must be a string", name,
				http.StatusBadRequest,
			)
		}
	}
	return normalized, nil
}

// holdsRoundedNumber indicates if a value decoded from JSON is, or contains, a number too large for a float64 to hold
// every integer.
func holdsRoundedNumber(value any) bool {
	switch v := value.(type) {
	case float64:
		return math.Abs(v) >= 1<<53
	case []any:
		for _, element := range v {
			if holdsRoundedNumber(element) {
				return true
			}
		}
	case map[string]any:
		for _, element := range v {
			if holdsRoundedNumber(element) {
				return true
			}
		}
	}
	return false
}
