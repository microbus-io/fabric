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

package dlru

import "time"

type cacheOptions struct {
	Bump     bool
	Compress bool
	MaxAge   time.Duration
}

// LoadOption customizes loading from the cache.
type LoadOption func(opts *cacheOptions)

// NoBump prevents a loaded element from being bumped to the head of the cache.
func NoBump() LoadOption {
	return func(opts *cacheOptions) {
		opts.Bump = false
	}
}

// Bump controls whether a loaded element is bumped to the head of the cache, where it is the last to be evicted when
// memory runs out. It does not extend the life of the element.
// The default behavior is to bump.
func Bump(bump bool) LoadOption {
	return func(opts *cacheOptions) {
		opts.Bump = bump
	}
}

// MaxAge indicates to discard elements that were stored longer ago than this. It can shorten the cache's max age but
// not extend it. The load removes an element that is too old from the cache, so later loads miss it too, whatever their
// max age. A ttl of zero or less does not lift the limit: every element is then too old.
func MaxAge(ttl time.Duration) LoadOption {
	return func(opts *cacheOptions) {
		opts.MaxAge = ttl
	}
}

// StoreOption customizes storing in the cache.
type StoreOption func(opts *cacheOptions)

// Compress indicates whether to compress the stored data. The default is not to compress. Loading an element decompresses
// it as needed.
func Compress(compress bool) StoreOption {
	return func(opts *cacheOptions) {
		opts.Compress = compress
	}
}
