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

package svcapi

import (
	"time"

	"github.com/microbus-io/fabric/cmd/genservice/testdata/src/srcapi"
)

// SrcThing is a type alias re-exporting the upstream domain type.
type SrcThing = srcapi.SrcThing

// Page is a generic page of items.
type Page[T any] struct {
	Items []T    `json:"items,omitzero"`
	Next  string `json:"next,omitzero"`
}

// ZoneName is an alias of a scalar type.
type ZoneName = string

// GracePeriod is an alias of a duration.
type GracePeriod = time.Duration
