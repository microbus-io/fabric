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

package lru

import "time"

type cacheOptions struct {
	Bump      bool
	Weight    int
	MaxAge    time.Duration
	hasMaxAge bool
}

// Option customizes loading from the cache or storing in it. An option that does not apply to an operation has no effect on
// it.
type Option func(opts *cacheOptions)

// Bump controls whether a loaded element is bumped to the head of the cache, where it is the last to be evicted when the
// weight limit is exceeded. It does not extend the life of the element. The default behavior is to bump.
// This option applies to load operations.
func Bump(bump bool) Option {
	return func(opts *cacheOptions) {
		opts.Bump = bump
	}
}

// NoBump prevents a loaded element from being bumped to the head of the cache.
// This option applies to load operations.
func NoBump() Option {
	return Bump(false)
}

// MaxAge indicates to discard elements that were stored longer ago than this. It can shorten the cache's max age but not
// extend it. The load removes an element that is too old from the cache, so later loads miss it too, whatever their max
// age. A max age of zero or less does not lift the limit: every element is then too old.
// This option applies to load operations.
func MaxAge(maxAge time.Duration) Option {
	return func(opts *cacheOptions) {
		opts.MaxAge = maxAge
		opts.hasMaxAge = true
	}
}

// Weight sets the weight of the element stored in the cache, which is 1 by default. The least recently used elements are
// evicted when the total weight of all elements exceeds the cache's weight limit. An element that by itself weighs more
// than the limit is not stored. A weight of zero or less is ignored.
// This option applies to store operations.
func Weight(weight int) Option {
	return func(opts *cacheOptions) {
		if weight > 0 {
			opts.Weight = weight
		}
	}
}
