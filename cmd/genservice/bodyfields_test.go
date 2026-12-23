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

package main

import (
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"github.com/microbus-io/testarossa"
)

type (
	bodyID struct {
		ID   int
		Name string `json:"name"`
	}
	bodyOther struct {
		ID    int
		Other int
	}
	bodyTagged struct {
		Tagged int `json:"ID"`
	}
	bodyDeep struct {
		bodyDeeper
		Deep int
	}
	bodyDeeper     struct{ ID int }
	BodyText       string
	bodyText       string
	BodyList       []bodyID
	BodyAlias      = bodyID
	BodyBox[T any] struct {
		Value T
	}

	bodyPlain struct {
		A       int
		B       int `json:"b"`
		C       int `json:",omitempty"`
		Ignored int `json:"-"`
		hidden  int
	}
	bodyPromoted         struct{ bodyID }
	bodyPromotedPointer  struct{ *BodyAlias }
	bodyPromotedGeneric  struct{ BodyBox[int] }
	bodyPromotedExternal struct{ *url.URL }
	bodyNamed            struct {
		bodyID `json:"id"`
	}
	bodyNotPromoted struct {
		bodyID `json:"-"`
	}
	bodyNonStruct struct {
		BodyText
		BodyList
		fmt.Stringer
	}
	bodyNonStructNamed struct {
		BodyText `json:"text"`
	}
	bodyNonStructHidden struct {
		bodyText `json:"text"`
	}
	bodyShallower struct {
		bodyID
		ID string
	}
	bodyAmbiguous struct {
		bodyID
		bodyOther
	}
	bodyAmbiguousAbove struct {
		bodyID
		bodyOther
		bodyDeep
	}
	bodyTaggedWins struct {
		bodyID
		bodyTagged
	}
	bodyLeft  struct{ bodyID }
	bodyRight struct{ bodyID }
	bodyTwice struct {
		bodyLeft
		bodyRight
		A int
	}
)

// TestJSONFieldNames checks the names of the fields of a struct against those that encoding/json gives them.
func TestJSONFieldNames(t *testing.T) {
	assert := testarossa.For(t)
	_ = bodyPlain{}.hidden

	const path = "bodyfields_test.go"
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	assert.NoError(err)
	svc := &service{
		structs:    map[string]*structDef{},
		nonStructs: map[string]typeDecl{},
	}
	collectStructs(svc, f, importsOf(path, f))

	for _, body := range []any{
		bodyPlain{C: 1},
		bodyPromoted{},
		bodyPromotedPointer{&BodyAlias{}},
		bodyPromotedGeneric{},
		bodyPromotedExternal{&url.URL{}},
		bodyNamed{},
		bodyNotPromoted{},
		bodyNonStruct{},
		bodyNonStructNamed{},
		bodyNonStructHidden{},
		bodyShallower{},
		bodyAmbiguous{},
		bodyAmbiguousAbove{},
		bodyTaggedWins{},
		bodyTwice{},
	} {
		name := reflect.TypeOf(body).Name()
		encoded, err := json.Marshal(body)
		assert.NoError(err)
		var fields map[string]json.RawMessage
		err = json.Unmarshal(encoded, &fields)
		assert.NoError(err)
		names, err := svc.jsonFieldNames(name, svc.structs[name].file, t.TempDir())
		assert.NoError(err)
		slices.Sort(names)
		assert.Equal(slices.Sorted(maps.Keys(fields)), names, name)
	}
}
