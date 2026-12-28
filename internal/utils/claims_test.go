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
	"math"
	"net/http"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"
)

func TestUtils_NormalizeClaims(t *testing.T) {
	t.Parallel()

	t.Run("accepted", func(t *testing.T) {
		assert := testarossa.For(t)

		type custom struct {
			Sub   string   `json:"sub"`
			Roles []string `json:"roles"`
		}
		var nilMap map[string]any
		for _, tc := range []struct {
			claims   any
			expected map[string]any
		}{
			{nil, map[string]any{}},
			{nilMap, map[string]any{}},
			{(*custom)(nil), map[string]any{}},
			{custom{Sub: "u", Roles: []string{"a"}}, map[string]any{"sub": "u", "roles": []any{"a"}}},
			{map[string]any{"uid": 1<<53 - 1, "low": -(1<<53 - 1)}, map[string]any{"uid": float64(1<<53 - 1), "low": -float64(1<<53 - 1)}},
			{map[string]any{"uid": "7300000000000000001", "rate": 0.25}, map[string]any{"uid": "7300000000000000001", "rate": 0.25}},
		} {
			normalized, err := NormalizeClaims(tc.claims)
			assert.Expect(
				normalized, tc.expected,
				err, nil,
			)
		}
	})

	t.Run("refused", func(t *testing.T) {
		assert := testarossa.For(t)

		for _, value := range []any{
			1 << 53,
			-(1 << 53),
			int64(math.MaxInt64),
			uint64(math.MaxUint64),
			[]int64{1, 1 << 60},
			map[string]any{"ids": []any{map[string]any{"id": 1 << 60}}},
		} {
			_, err := NormalizeClaims(map[string]any{"sub": "u", "uid": value})
			assert.Contains(err, "'uid'")
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		}
		for _, claims := range []any{"u", 5, true, []string{"u"}} {
			_, err := NormalizeClaims(claims)
			assert.Contains(err, "JSON object")
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		}
		_, err := NormalizeClaims(map[string]any{"sub": func() {}})
		assert.Error(err)
	})
}
