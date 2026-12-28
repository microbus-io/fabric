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
	"encoding/json/jsontext"
	"encoding/json/v2"
	"math"
	"net/http"
	"strconv"

	"github.com/microbus-io/errors"
)

// NormalizeClaims returns the claims of a token as those who read the token decode them from JSON. It returns a 400 if
// the claims are not an object, or if one of them holds a number of 2^53 or more, which a reader would round. Nil claims
// are an empty object.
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
			return nil, errors.New("claim '%s' holds a number of 2^53 or more, which must be a string", name,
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

// ResolveClaimNumbers replaces the numbers of claims that a JWT parser read as [jsonv1.Number], at any depth: an integer
// whose magnitude is under 2^53, or one with a fraction or an exponent, with a float64, a larger integer that an int64
// holds with an int64, and a number beyond the range of a float64 with a [jsontext.Value] of its text. The JWT parser
// reads exp, nbf and iat only as a float64 or a json.Number, so the numbers it validates stay float64. boolexp evaluates
// an int64 as it is, where a jsontext.Value would be decoded on every evaluation.
func ResolveClaimNumbers(claims map[string]any) {
	for k, v := range claims {
		claims[k] = resolveClaimNumber(v)
	}
}

// resolveClaimNumber resolves the numbers of one claim value, as [ResolveClaimNumbers] describes.
func resolveClaimNumber(v any) any {
	switch vv := v.(type) {
	case jsonv1.Number:
		s := string(vv)
		i, err := strconv.ParseInt(s, 10, 64)
		if err == nil {
			if i > -(1<<53) && i < 1<<53 {
				return float64(i)
			}
			return i
		}
		f, err := strconv.ParseFloat(s, 64)
		if err == nil {
			return f
		}
		return jsontext.Value(s)
	case map[string]any:
		for k, e := range vv {
			vv[k] = resolveClaimNumber(e)
		}
	case []any:
		for i, e := range vv {
			vv[i] = resolveClaimNumber(e)
		}
	}
	return v
}
