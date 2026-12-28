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
	"strconv"
	"strings"
	"testing"

	"github.com/microbus-io/testarossa"
)

// TestEmitIntermediateInboundTimeBudget pins that an inbound event's hook writes its TimeBudget string as a Go
// duration, which needs the time package imported into intermediate.go.
func TestEmitIntermediateInboundTimeBudget(t *testing.T) {
	assert := testarossa.For(t)
	srcDir := t.TempDir()
	err := os.WriteFile(filepath.Join(srcDir, "definition.go"), []byte("package srcapi\n\n"+
		"import \"github.com/microbus-io/fabric/define\"\n\n"+
		"const Hostname = \"src.example\"\n\n"+
		"var OnThing = define.OutboundEvent{Name: \"OnThing\", Host: Hostname, Method: \"POST\", Route: \":417/on-thing\", In: OnThingIn{}, Out: OnThingOut{}}\n\n"+
		"type OnThingIn struct{}\n\n"+
		"type OnThingOut struct{}\n"), 0o644)
	if !assert.NoError(err) {
		return
	}
	sinkDir := t.TempDir()
	err = os.WriteFile(filepath.Join(sinkDir, "definition.go"), []byte("package sinkapi\n\n"+
		"import (\n\t\"time\"\n\n\t\"example.com/src/srcapi\"\n\t\"github.com/microbus-io/fabric/define\"\n)\n\n"+
		"const (\n\tHostname = \"sink.example\"\n\tVersion = 1\n\tDescription = `Sink.`\n)\n\n"+
		"var OnThing = define.InboundEvent{Name: \"OnThing\", Source: srcapi.OnThing, TimeBudget: \"5s\"}\n"), 0o644)
	if !assert.NoError(err) {
		return
	}
	src, err := parseService(srcDir)
	if !assert.NoError(err) {
		return
	}
	svc, err := parseService(sinkDir)
	if !assert.NoError(err) {
		return
	}
	out, err := emitIntermediate(svc, "sink", "example.com/sink/sinkapi", "example.com/sink/resources", "",
		func(string) (*service, error) { return src, nil })
	if !assert.NoError(err) {
		return
	}
	f, err := parser.ParseFile(token.NewFileSet(), "intermediate.go", out, parser.ImportsOnly)
	if !assert.NoError(err) {
		return
	}
	imported := map[string]bool{}
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		imported[path] = true
	}
	assert.True(imported["time"], "intermediate.go does not import time:\n%s", out)
	assert.Contains(string(out), "sub.TimeBudget(5 * time.Second)")
}

// TestSubOptions pins the subscription options of a feature, which read their values from its declaration.
func TestSubOptions(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	for attrs, expected := range map[string]string{
		"": "",
		`RequiredClaims: "roles->'a'", TimeBudget: "5s", LoadBalancing: "workers", Manual: true, Tags: []string{"a", "b"},`: "sub.RequiredClaims(svcapi.F.RequiredClaims), sub.TimeBudget(5 * time.Second), " +
			"sub.Queue(svcapi.F.LoadBalancing), sub.Manual(), sub.Tag(svcapi.F.Tags...)",
		"LoadBalancing: define.None, Tags: nil,": "sub.NoQueue()",
		"LoadBalancing: define.Default,":         "sub.DefaultQueue()",
	} {
		svc, err := parseService(writeDefinition(t, `var F = define.Web{Name: "F", Host: Hostname, Method: "GET", Route: "/f", `+attrs+"}"))
		if assert.NoError(err, attrs) {
			assert.Equal(expected, strings.Join(subOptions(svc, svc.features[0]), ", "), attrs)
		}
	}
}

func TestGoDuration(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	for s, expected := range map[string]string{
		"5s":     "5 * time.Second",
		"1s":     "time.Second",
		"90s":    "90 * time.Second",
		"1.5s":   "1500 * time.Millisecond",
		"1h30m":  "90 * time.Minute",
		"6h":     "6 * time.Hour",
		"1m":     "time.Minute",
		"250ms":  "250 * time.Millisecond",
		"3us":    "3 * time.Microsecond",
		"1ns":    "time.Nanosecond",
		"1500ns": "1500 * time.Nanosecond",
	} {
		assert.Equal(expected, goDuration(s), s)
	}
}

// TestEmitIntermediateStructConfigRule pins the validation rules that a struct config may declare.
func TestEmitIntermediateStructConfigRule(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	rules := map[string]bool{
		"":                   true,
		"json":               true,
		"JSON":               true,
		"optional json":      true,
		"OPTIONAL  json":     true,
		"url":                false,
		"optional url":       false,
		"optional\tjson":     false, // The runtime refuses it too
		"optional j\u017fon": false,
		"optional":           true, // The validator decodes a value that is not empty, as with no rule
	}
	for rule, ok := range rules {
		dir := writeAPIFiles(t, map[string]string{
			"definition.go": apiHeader() +
				"var Policy = define.Config{Name: \"Policy\", Value: PolicyValue{}, Validation: `" + rule + "`}\n\n" +
				"type PolicyValue struct {\n\tLimit int `json:\"limit,omitzero\"`\n}\n",
		})
		svc, err := parseService(dir)
		if !assert.NoError(err, rule) {
			continue
		}
		_, err = emitIntermediate(svc, "svc", "my.service/svcapi", "my.service/resources", "",
			func(string) (*service, error) { return nil, nil })
		if ok {
			assert.NoError(err, rule)
		} else if assert.Error(err, rule) {
			assert.Contains(err.Error(), "must be `json` or `optional json`", rule)
		}
	}
}
