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
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/microbus-io/testarossa"
)

func TestPathPackageName(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	for path, expected := range map[string]string{
		"time":                          "time",
		"net/http":                      "http",
		"math/rand/v2":                  "rand",
		"github.com/golang-jwt/jwt/v5":  "jwt",
		"github.com/microbus-io/errors": "errors",
		"v2":                            "v2",
	} {
		assert.Equal(expected, pathPackageName(path), path)
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	file := func(specs ...fileImport) *fileImports {
		return &fileImports{name: "definition.go", specs: specs}
	}
	testCases := []struct {
		name     string
		file     *fileImports
		q        string
		expected importRef
		err      string
	}{
		{"by path", file(fileImport{path: "net/url"}), "url", importRef{"url", "net/url", false}, ""},
		{"major version element", file(fileImport{path: "github.com/golang-jwt/jwt/v5"}), "jwt",
			importRef{"jwt", "github.com/golang-jwt/jwt/v5", false}, ""},
		{"alias", file(fileImport{alias: "trace", path: "go.opentelemetry.io/proto/otlp/trace/v1"}), "trace",
			importRef{"trace", "go.opentelemetry.io/proto/otlp/trace/v1", true}, ""},
		{"alias beside the path's name", file(fileImport{path: "example.net/wire"}, fileImport{alias: "wire", path: "example.net/other/wire"}), "wire",
			importRef{"wire", "example.net/other/wire", true}, ""},
		{"no import binds it", file(fileImport{path: "go.opentelemetry.io/proto/otlp/trace/v1"}), "v1",
			importRef{}, "import the package that declares v1 (among go.opentelemetry.io/proto/otlp/trace/v1) under the alias v1"},
		{"two paths suggest it", file(fileImport{path: "example.net/a/core"}, fileImport{path: "example.net/b/core"}), "core",
			importRef{}, "all suggest the name core"},
		{"blank and dot imports bind nothing", file(fileImport{alias: "_", path: "embed"}, fileImport{alias: ".", path: "example.net/dot"}), "embed",
			importRef{}, "no import binds embed"},
	}
	for _, tc := range testCases {
		ref, err := resolve(tc.file, tc.q)
		if tc.err != "" {
			if assert.Error(err, tc.name) {
				assert.Contains(err.Error(), tc.err, tc.name)
			}
			continue
		}
		if assert.NoError(err, tc.name) {
			assert.Equal(tc.expected, ref, tc.name)
		}
	}
}

func TestCheckTimeImports(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	for _, tc := range []struct {
		spec fileImport
		err  string
	}{
		{fileImport{path: "time"}, ""},
		{fileImport{alias: "time", path: "time"}, ""},
		{fileImport{alias: "_", path: "example.net/time"}, ""},
		{fileImport{alias: "clock", path: "time"}, "without an alias, not as clock"},
		{fileImport{alias: "time", path: "example.net/clock"}, "under an alias other than time"},
		{fileImport{path: "example.org/resolution/time"}, "under an alias other than time"},
	} {
		err := checkTimeImports(&fileImports{name: "definition.go", specs: []fileImport{tc.spec}})
		if tc.err == "" {
			assert.NoError(err, tc.spec)
		} else if assert.Error(err, tc.spec) {
			assert.Contains(err.Error(), tc.err, tc.spec)
		}
	}
}

// writeAPIFiles writes the named files of an api package into a temp dir and returns the dir.
func writeAPIFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, src := range files {
		err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644)
		testarossa.For(t).NoError(err)
	}
	return dir
}

// apiHeader is the start of a definition.go with the given imports besides define.
func apiHeader(imports ...string) string {
	return "package svcapi\n\nimport (\n\t\"github.com/microbus-io/fabric/define\"\n\t" + strings.Join(imports, "\n\t") + "\n)\n\n" +
		"const (\n\tHostname = \"my.service\"\n\tVersion = 1\n\tDescription = `My service.`\n)\n\n"
}

func TestParseServiceResolvesEachFile(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Two files that give one name to different packages each keep their own meaning
	dir := writeAPIFiles(t, map[string]string{
		"definition.go": apiHeader(`w "example.net/wire"`) +
			"var Send = define.Function{Name: \"Send\", Host: Hostname, Method: \"POST\", Route: \"/send\", In: SendIn{}, Out: SendOut{}}\n\n" +
			"type SendIn struct {\n\tCode w.Code `json:\"code,omitzero\"`\n}\n",
		"out.go": "package svcapi\n\nimport w \"example.net/other\"\n\n" +
			"type SendOut struct {\n\tTick w.Tick `json:\"tick,omitzero\"`\n}\n",
	})
	svc, err := parseService(dir)
	if !assert.NoError(err) {
		return
	}
	assert.Expect(
		svc.fieldsOf("SendIn")[0].refs, []importRef{{"w", "example.net/wire", true}},
		svc.fieldsOf("SendOut")[0].refs, []importRef{{"w", "example.net/other", true}},
	)

	// A type genservice cannot write is reported rather than copied
	dir = writeAPIFiles(t, map[string]string{
		"definition.go": apiHeader(`"net/url"`) +
			"var S = define.Function{Name: \"S\", Host: Hostname, Method: \"POST\", Route: \"/s\", In: SIn{}, Out: SOut{}}\n\n" +
			"type SIn struct {\n\tItems []struct{ U url.URL } `json:\"items,omitzero\"`\n}\n\ntype SOut struct{}\n",
	})
	_, err = parseService(dir)
	if assert.Error(err) {
		assert.Contains(err.Error(), "declare it as a named type")
	}
}

func TestParseServiceNamesAndDurations(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, tc := range []struct {
		decl string
		err  string
	}{
		{"var Tick = define.Ticker{Name: \"Tick\", Interval: \"30s\"}", ""},
		{"var F = define.Function{Name: \"F\", Host: Hostname, Method: \"GET\", Route: \"/f\", TimeBudget: \"1.5s\", In: FIn{}, Out: FOut{}}\ntype FIn struct{}\ntype FOut struct{}", ""},
		{"var F = define.Function{Name: \"F\", Host: Hostname, Method: \"GET\", Route: \"/f\", TimeBudget: \"\", In: FIn{}, Out: FOut{}}\ntype FIn struct{}\ntype FOut struct{}", ""},
		{"var Tick = define.Ticker{Name: \"Tick\"}", "Interval field of Tick is required"},
		{"var Tick = define.Ticker{Name: \"Tick\", Interval: \"5 sec\"}", "must be a positive duration"},
		{"var Tick = define.Ticker{Name: \"Tick\", Interval: \"0s\"}", "must be a positive duration"},
		{"var F = define.Function{Name: \"F\", Host: Hostname, Method: \"GET\", Route: \"/f\", TimeBudget: \"-1s\"}", "must be a positive duration"},
		{"var poll = define.Ticker{Name: \"poll\", Interval: \"1s\"}", `declare poll as Poll`},
		{"var _poll = define.Ticker{Name: \"_poll\", Interval: \"1s\"}", `declare _poll as Poll`},
		{"var hello = define.Config{Name: \"hello\", Value: string(\"\")}", `declare hello as Hello`},
	} {
		_, err := parseService(writeAPIFiles(t, map[string]string{"definition.go": apiHeader() + tc.decl + "\n"}))
		if tc.err == "" {
			assert.NoError(err, tc.decl)
		} else if assert.Error(err, tc.decl) {
			assert.Contains(err.Error(), tc.err, tc.decl)
		}
	}
}

func TestImportSetLines(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	set := importSet{}
	set.addPaths("context", "time")
	set.add(
		importRef{"time", "time", true}, // a redundant alias is the same import, written with its alias
		importRef{"trace", "go.opentelemetry.io/proto/otlp/trace/v1", true},
		importRef{"jwt", "github.com/golang-jwt/jwt/v5", false},
		importRef{"src", "example.com/src/srcapi", true},
	)
	lines := set.lines()
	assert.Equal([]string{`"context"`, `time "time"`}, lines.Std)
	assert.Equal([]string{`src "example.com/src/srcapi"`, `"github.com/golang-jwt/jwt/v5"`,
		`trace "go.opentelemetry.io/proto/otlp/trace/v1"`}, lines.Ext)

	// Merging keeps an alias, whichever set comes last
	set = importSet{}
	set.add(importRef{"wire", "example.net/wire", true})
	set.merge(importSet{{"wire", "example.net/wire"}: false})
	assert.True(set[[2]string{"wire", "example.net/wire"}])
}

func TestAppendGoDeclsImportBindings(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	testCases := []struct {
		name     string
		imports  string // the import block of the hand-written file
		use      string // a declaration that uses the imports
		needed   importRef
		expected []string
	}{
		{"same bare import", `"time"`, `var _ = time.Now`, pathRef("time"),
			[]string{`"time"`}},
		{"blank import", `_ "time"`, ``, pathRef("time"),
			[]string{`_ "time"`, `"time"`}},
		{"import under another alias", `t "time"`, `var _ = t.Now`, pathRef("time"),
			[]string{`t "time"`, `"time"`}},
		{"same alias", `trace "go.opentelemetry.io/proto/otlp/trace/v1"`, `var _ trace.Span`,
			importRef{"trace", "go.opentelemetry.io/proto/otlp/trace/v1", true},
			[]string{`trace "go.opentelemetry.io/proto/otlp/trace/v1"`}},
		{"alias the path suggests beside a bare import", `"github.com/golang-jwt/jwt/v5"`, `var _ jwt.MapClaims`,
			importRef{"jwt", "github.com/golang-jwt/jwt/v5", true},
			[]string{`"github.com/golang-jwt/jwt/v5"`}},
		{"other alias beside a bare import", `"example.net/foreign"`, `var _ = foreign.Code`,
			importRef{"payload", "example.net/foreign", true},
			[]string{`"example.net/foreign"`, `payload "example.net/foreign"`}},
		{"bare import of the api package", `"example.com/svc/svcapi"`, `var _ = svcapi.Hostname`,
			importRef{"svcapi", "example.com/svc/svcapi", false},
			[]string{`"example.com/svc/svcapi"`}},
		{"name aliased to another package", "\"example.com/src/srcapi\"\n\tsrcapi \"example.com/other/srcapi\"", `var _ = srcapi.Hostname`,
			importRef{"srcapi", "example.com/src/srcapi", true},
			[]string{`"example.com/src/srcapi"`, `srcapi "example.com/other/srcapi"`, `srcapi "example.com/src/srcapi"`}},
	}
	for _, tc := range testCases {
		orig := "package svc\n\nimport (\n\t" + tc.imports + "\n)\n\n" + tc.use + "\n"
		needed := importSet{}
		needed.add(tc.needed)
		out, err := appendGoDecls([]byte(orig), needed, []byte("var _ = 0\n"))
		if !assert.NoError(err, tc.name) {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), "", out, parser.ImportsOnly)
		if !assert.NoError(err, tc.name) {
			continue
		}
		var specs []string
		for _, imp := range f.Imports {
			spec := imp.Path.Value
			if imp.Name != nil {
				spec = imp.Name.Name + " " + spec
			}
			specs = append(specs, spec)
		}
		slices.Sort(specs)
		slices.Sort(tc.expected)
		assert.Equal(tc.expected, specs, "%s:\n%s", tc.name, strconv.Quote(string(out)))
	}
}
