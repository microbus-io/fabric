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
	"testing"

	"github.com/microbus-io/testarossa"
)

// TestEmitIntermediateInboundTimeBudgetImport pins that the package of an inbound event's TimeBudget is imported
// into intermediate.go, which renders it in the hook's sub.TimeBudget option.
func TestEmitIntermediateInboundTimeBudgetImport(t *testing.T) {
	assert := testarossa.For(t)
	srcDir := t.TempDir()
	err := os.WriteFile(filepath.Join(srcDir, "definition.go"), []byte("package srcapi\n\n"+
		"import \"github.com/microbus-io/fabric/define\"\n\n"+
		"const Hostname = \"src.example\"\n\n"+
		"var OnThing = define.OutboundEvent{Host: Hostname, Method: \"POST\", Route: \":417/on-thing\", In: OnThingIn{}, Out: OnThingOut{}}\n\n"+
		"type OnThingIn struct{}\n\n"+
		"type OnThingOut struct{}\n"), 0o644)
	if !assert.NoError(err) {
		return
	}
	sinkDir := t.TempDir()
	err = os.WriteFile(filepath.Join(sinkDir, "definition.go"), []byte("package sinkapi\n\n"+
		"import (\n\t\"time\"\n\n\t\"example.com/src/srcapi\"\n\t\"github.com/microbus-io/fabric/define\"\n)\n\n"+
		"const (\n\tHostname = \"sink.example\"\n\tVersion = 1\n\tDescription = `Sink.`\n)\n\n"+
		"var OnThing = define.InboundEvent{Source: srcapi.OnThing, TimeBudget: 5 * time.Second}\n"), 0o644)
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
}
