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
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/microbus-io/testarossa"
	"go.yaml.in/yaml/v3"
)

// writeDefinition writes a minimal api-package definition.go, importing define and time, into a temp dir and
// returns the dir.
func writeDefinition(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	src := "package svcapi\n\nimport (\n\t\"time\"\n\n\t\"github.com/microbus-io/fabric/define\"\n)\n\n" +
		"const Hostname = \"my.service\"\n\n" + body + "\n"
	err := os.WriteFile(filepath.Join(dir, "definition.go"), []byte(src), 0o644)
	testarossa.For(t).NoError(err)
	return dir
}

// TestParseServiceRequiresName pins that every declaration sets Name to the name of its var, as a string literal.
func TestParseServiceRequiresName(t *testing.T) {
	assert := testarossa.For(t)
	for _, decl := range []string{
		"var Tick = define.Ticker{Interval: \"1m\"}",
		"var Tick = define.Ticker{Name: \"Tock\", Interval: \"1m\"}",
		"var Tick = define.Ticker{Name: \"tick\", Interval: \"1m\"}",
		"const tickName = \"Tick\"\n\nvar Tick = define.Ticker{Name: tickName, Interval: \"1m\"}",
	} {
		_, err := parseService(writeDefinition(t, decl))
		if assert.Error(err, decl) {
			assert.Contains(err.Error(), `set the Name field of Tick to "Tick"`)
		}
	}
	_, err := parseService(writeDefinition(t, "var Tick = define.Ticker{Name: `Tick`, Interval: \"1m\"}"))
	assert.NoError(err)
}

// TestParseServiceRequiresInboundSourceName pins that an inbound event is named after its source event.
func TestParseServiceRequiresInboundSourceName(t *testing.T) {
	assert := testarossa.For(t)
	parse := func(decl string) error {
		dir := t.TempDir()
		src := "package sinkapi\n\nimport (\n\t\"example.com/src/srcapi\"\n\t\"github.com/microbus-io/fabric/define\"\n)\n\n" +
			"const Hostname = \"sink.example\"\n\n" + decl + "\n"
		err := os.WriteFile(filepath.Join(dir, "definition.go"), []byte(src), 0o644)
		if err != nil {
			return err
		}
		_, err = parseService(dir)
		return err
	}
	err := parse("var OnThing1 = define.InboundEvent{Name: \"OnThing1\", Source: srcapi.OnThing}")
	if assert.Error(err) {
		assert.Contains(err.Error(), "rename inbound event OnThing1 to OnThing")
	}
	err = parse("var OnThing = define.InboundEvent{Name: \"OnThing\", Source: srcapi.OnThing}")
	assert.NoError(err)
	for _, decl := range []string{
		"var OnStartup = define.InboundEvent{Name: \"OnStartup\", Source: srcapi.OnStartup}",
		"var OnSrcShutdown = define.InboundEvent{Name: \"OnSrcShutdown\", Source: srcapi.OnShutdown}",
	} {
		err = parse(decl)
		if assert.Error(err, decl) {
			assert.Contains(err.Error(), "rename the source event srcapi.On")
		}
	}
}

// TestParseServiceRejectsLifecycleNames pins that no feature is named after a lifecycle callback of a microservice.
func TestParseServiceRejectsLifecycleNames(t *testing.T) {
	assert := testarossa.For(t)
	for _, decl := range []string{
		"var OnStartup = define.OutboundEvent{Name: \"OnStartup\", Host: Hostname, Method: \"POST\", Route: \":417/on-startup\", In: OnStartupIn{}, Out: OnStartupOut{}}\n\ntype OnStartupIn struct{}\n\ntype OnStartupOut struct{}",
		"var OnShutdown = define.Ticker{Name: \"OnShutdown\", Interval: \"1m\"}",
	} {
		_, err := parseService(writeDefinition(t, decl))
		if assert.Error(err, decl) {
			assert.Contains(err.Error(), "it is a lifecycle callback of a microservice")
		}
	}
}

// TestParseServiceRejectsConnectorConfigNames pins that no config's accessors hide the connector's.
func TestParseServiceRejectsConnectorConfigNames(t *testing.T) {
	assert := testarossa.For(t)
	for _, name := range []string{"Deployment", "Description", "Hostname", "ID", "IsStarted", "Locality", "Plane"} {
		_, err := parseService(writeDefinition(t, "var "+name+" = define.Config{Name: \""+name+"\", Value: string(\"\")}"))
		if assert.Error(err, name) {
			assert.Contains(err.Error(), "rename config "+name)
		}
	}
	// Only a config has a getter and a setter
	_, err := parseService(writeDefinition(t, "var Plane = define.Ticker{Name: \"Plane\", Interval: \"1m\"}"))
	assert.NoError(err)
}

// TestParseServiceRejectsOtherDeclarationForms pins that a feature declared in a form that genservice does not read
// fails the generation, rather than go missing from it.
func TestParseServiceRejectsOtherDeclarationForms(t *testing.T) {
	assert := testarossa.For(t)
	tick := "define.Ticker{Name: \"Tick\", Interval: \"1m\"}"
	for _, decl := range []string{
		"var Tick, Tock = " + tick + ", define.Ticker{Name: \"Tock\", Interval: \"1m\"}",
		"var Tick = &" + tick,
		"var Tick = (" + tick + ")",
		"var Tick define.Ticker = " + tick,
		"var Tick define.Ticker",
		"var Ticks = []define.Ticker{{Name: \"Tick\", Interval: \"1m\"}}",
		"type ticker = define.Ticker\n\nvar Tick = ticker{Name: \"Tick\", Interval: \"1m\"}",
		"func newTick() define.Ticker {\n\treturn " + tick + "\n}\n\nvar Tick = newTick()",
	} {
		_, err := parseService(writeDefinition(t, decl))
		if assert.Error(err, decl) {
			assert.Contains(err.Error(), "definition.go:11: declare a feature as var MyFeature = define.Ticker{...}", decl)
		}
	}

	// Several vars in one block are each in the form
	svc, err := parseService(writeDefinition(t, "var (\n\tTick = "+tick+"\n\tTock = define.Ticker{Name: \"Tock\", Interval: \"1m\"}\n)"))
	if assert.NoError(err) {
		assert.Len(svc.features, 2)
	}
}

// TestParseServiceRejectsDefineAlias pins that the define package is imported under its own name.
func TestParseServiceRejectsDefineAlias(t *testing.T) {
	assert := testarossa.For(t)
	for alias, ok := range map[string]bool{"": true, "define ": true, "d ": false, ". ": false} {
		dir := t.TempDir()
		src := "package svcapi\n\nimport " + alias + "\"github.com/microbus-io/fabric/define\"\n\nvar Tick = define.Ticker{Name: \"Tick\", Interval: \"1m\"}\n"
		err := os.WriteFile(filepath.Join(dir, "definition.go"), []byte(src), 0o644)
		assert.NoError(err)
		_, err = parseService(dir)
		if ok {
			assert.NoError(err, alias)
		} else if assert.Error(err, alias) {
			assert.Contains(err.Error(), "import github.com/microbus-io/fabric/define without an alias")
		}
	}
}

// TestParseServiceRejectsBacktickGodoc pins the sibling rule for a feature's godoc.
func TestParseServiceRejectsBacktickGodoc(t *testing.T) {
	assert := testarossa.For(t)
	body := "// MyConfig holds a wei" + "`" + "rd value.\nvar MyConfig = define.Config{Name: \"MyConfig\", Default: \"x\" }"
	_, err := parseService(writeDefinition(t, body))
	if assert.Error(err) {
		assert.Contains(err.Error(), "MyConfig")
		assert.Contains(err.Error(), "backtick")
	}
}

// TestParseServiceRejectsNonLiteralAttributes pins that a define.* field the readers cannot read, such as one
// backed by a named constant, is rejected rather than generated as if it were unset.
func TestParseServiceRejectsNonLiteralAttributes(t *testing.T) {
	assert := testarossa.For(t)
	consts := "const (\n\tstr = \"x\"\n\tflag = true\n\tlimit = 10.0\n)\n" +
		"var (\n\tstrs = []string{\"a\"}\n\tnums = []float64{1}\n\tzero = 0\n)\n"
	for _, tc := range []struct{ field, want, decl string }{
		{"Method", "string literal", `define.Function{Name: "Feature", Host: Hostname, Method: str, Route: "/f"}`},
		{"Route", "string literal", `define.Function{Name: "Feature", Host: Hostname, Method: "GET", Route: str}`},
		{"RequiredClaims", "string literal", `define.Function{Name: "Feature", Host: Hostname, Method: "GET", Route: "/f", RequiredClaims: str}`},
		{"LoadBalancing", "define.None", `define.Function{Name: "Feature", Host: Hostname, Method: "GET", Route: "/f", LoadBalancing: str}`},
		{"LoadBalancing", "define.None", `define.InboundEvent{Name: "Feature", LoadBalancing: define.Other}`},
		{"Manual", "true or false", `define.Function{Name: "Feature", Host: Hostname, Method: "GET", Route: "/f", Manual: flag}`},
		{"Tags", "[]string literal", `define.Function{Name: "Feature", Host: Hostname, Method: "GET", Route: "/f", Tags: strs}`},
		{"Tags", "[]string literal", `define.Web{Name: "Feature", Host: Hostname, Method: "GET", Route: "/f", Tags: []string{"a", str}}`},
		{"TimeBudget", "duration string literal", `define.Function{Name: "Feature", Host: Hostname, Method: "GET", Route: "/f", TimeBudget: str}`},
		{"TimeBudget", "duration string literal", `define.InboundEvent{Name: "Feature", TimeBudget: 5 * time.Second}`},
		{"Interval", "duration string literal", `define.Ticker{Name: "Feature", Interval: time.Minute}`},
		{"Default", "string literal", `define.Config{Name: "Feature", Value: string(""), Default: str}`},
		{"Validation", "string literal", `define.Config{Name: "Feature", Value: int(0), Validation: str}`},
		{"Secret", "true or false", `define.Config{Name: "Feature", Value: string(""), Secret: flag}`},
		{"Secret", "true or false", `define.Config{Name: "Feature", Value: string(""), Secret: !false}`},
		{"Callback", "true or false", `define.Config{Name: "Feature", Value: string(""), Callback: flag}`},
		{"Value", "type carrier", `define.Config{Name: "Feature", Value: zero}`},
		{"Kind", "define.Counter", `define.Metric{Name: "Feature", Kind: str, Value: int(0)}`},
		{"Kind", "define.Counter", `define.Metric{Name: "Feature", Kind: "Counter", Value: int(0)}`},
		{"OTelName", "string literal", `define.Metric{Name: "Feature", Kind: define.Counter, Value: int(0), OTelName: str}`},
		{"Labels", "[]string literal", `define.Metric{Name: "Feature", Kind: define.Counter, Value: int(0), Labels: strs}`},
		{"Buckets", "[]float64 literal", `define.Metric{Name: "Feature", Kind: define.Histogram, Value: float64(0), Buckets: nums}`},
		{"Buckets", "[]float64 literal", `define.Metric{Name: "Feature", Kind: define.Histogram, Value: float64(0), Buckets: []float64{1, limit}}`},
		{"Observable", "true or false", `define.Metric{Name: "Feature", Kind: define.Gauge, Value: int(0), Observable: flag}`},
	} {
		_, err := parseService(writeDefinition(t, consts+"var Feature = "+tc.decl))
		if assert.Error(err, tc.decl) {
			assert.Contains(err.Error(), tc.field+" field of Feature", tc.decl)
			assert.Contains(err.Error(), tc.want, tc.decl)
		}
	}
}

// TestParseServiceRejectsInvalidQueue pins that a queue name that a subscription refuses is rejected, rather than fail the
// microservice when it starts.
func TestParseServiceRejectsInvalidQueue(t *testing.T) {
	assert := testarossa.For(t)
	for _, decl := range []string{
		`define.Function{Name: "Feature", Host: Hostname, Method: "GET", Route: "/f", LoadBalancing: "%s"}`,
		`define.InboundEvent{Name: "Feature", LoadBalancing: "%s"}`,
	} {
		for queue, want := range map[string]string{
			"my-queue":                "invalid queue name",
			strings.Repeat("q", 1025): "queue name too long",
		} {
			_, err := parseService(writeDefinition(t, "var Feature = "+fmt.Sprintf(decl, queue)))
			assert.Contains(err, "LoadBalancing field of Feature")
			assert.Contains(err, want)
		}
	}
}

// TestParseServiceRejectsInvalidRequiredClaims pins that an expression that a subscription refuses is rejected, rather
// than fail the microservice when it starts.
func TestParseServiceRejectsInvalidRequiredClaims(t *testing.T) {
	assert := testarossa.For(t)
	for _, decl := range []string{
		`define.Function{Name: "Feature", Host: Hostname, Method: "GET", Route: "/f", RequiredClaims: %q}`,
		`define.InboundEvent{Name: "Feature", RequiredClaims: %q}`,
	} {
		for _, claims := range []string{"roles->", "(roles->'a'", "x=~'['", "scopes.read:orders"} {
			_, err := parseService(writeDefinition(t, "var Feature = "+fmt.Sprintf(decl, claims)))
			assert.Contains(err, "RequiredClaims field of Feature", claims)
		}
	}
}

// TestParseServiceAcceptsLiteralAttributes pins that the literal forms of each define.* field parse, and that the
// readers return their values.
func TestParseServiceAcceptsLiteralAttributes(t *testing.T) {
	assert := testarossa.For(t)
	body := "var F = define.Function{Name: \"F\", Host: Hostname, Method: \"GET\", Route: `/f`, RequiredClaims: \"roles->'a'\",\n" +
		"\tTimeBudget: \"5s\", LoadBalancing: \"my.queue\", Manual: true, Tags: []string{\"python\", `gpu`}, In: FIn{}, Out: FOut{}}\n" +
		"var G = define.Function{Name: \"G\", Host: Hostname, Method: \"GET\", Route: \"/g\", TimeBudget: `1m`, LoadBalancing: define.None, Manual: false,\n" +
		"\tIn: GIn{}, Out: GOut{}}\n" +
		"var H = define.Web{Name: \"H\", Host: Hostname, Method: \"GET\", Route: \"/h\", TimeBudget: \"1.5s\", LoadBalancing: define.Default}\n" +
		"var C = define.Config{Name: \"C\", Value: time.Duration(0), Default: \"5s\", Validation: `dur [1s,]`, Secret: true, Callback: false}\n" +
		"var S = define.Config{Name: \"S\", Value: Policy{}, Validation: \"json\"}\n" +
		"var M = define.Metric{Name: \"M\", Kind: define.Histogram, Value: float64(0), Buckets: []float64{0.1, 1e3, -1, 2 * 5}, Labels: []string{\"op\"}, OTelName: \"m_seconds\", Observable: true}\n" +
		"var N = define.Metric{Name: \"N\", Kind: \"counter\", Value: int(0), OTelName: \"n\"}\n" +
		"var T = define.Ticker{Name: \"T\", Interval: \"30s\"}\n" +
		"type Policy struct{}\n" +
		"type FIn struct{}\n" +
		"type FOut struct{}\n" +
		"type GIn struct{}\n" +
		"type GOut struct{}\n"
	svc, err := parseService(writeDefinition(t, body))
	if !assert.NoError(err) {
		return
	}
	features := map[string]feature{}
	for _, f := range svc.features {
		features[f.name] = f
	}
	c := buildConfig(svc, features["C"])
	assert.Expect(
		c.Validation, "dur [1s,]",
		c.Default, "5s",
		c.Secret, true,
		stringSlice(features["F"].attrs["Tags"]), []string{"python", "gpu"},
		loadBalancingValue(features["F"].attrs["LoadBalancing"]), "my.queue",
		loadBalancingValue(features["G"].attrs["LoadBalancing"]), "none",
		metricKind(features["N"].attrs["Kind"]), "counter",
	)
}

// TestParseServiceValueTypes pins the type of a config's or metric's value: the type a carrier names, the Go type of
// a bare literal, string for a config without a Value, and int for a metric without one.
func TestParseServiceValueTypes(t *testing.T) {
	assert := testarossa.For(t)
	for _, tc := range []struct{ decl, want string }{
		{`define.Config{Name: "V"}`, "string"},
		{`define.Config{Name: "V", Value: ""}`, "string"},
		{`define.Config{Name: "V", Value: 0}`, "int"},
		{`define.Config{Name: "V", Value: 0.0}`, "float64"},
		{`define.Config{Name: "V", Value: false}`, "bool"},
		{`define.Config{Name: "V", Value: time.Duration(0)}`, "time.Duration"},
		{`define.Metric{Name: "V", Kind: define.Counter, OTelName: "m"}`, "int"},
		{`define.Metric{Name: "V", Kind: define.Counter, Value: 0, OTelName: "m"}`, "int"},
		{`define.Metric{Name: "V", Kind: define.Gauge, Value: 0.0, OTelName: "m"}`, "float64"},
		{`define.Metric{Name: "V", Kind: define.Gauge, Value: float64(0), OTelName: "m"}`, "float64"},
		{`define.Metric{Name: "V", Kind: define.Gauge, Value: uint32(0), OTelName: "m"}`, "uint32"},
		{`define.Metric{Name: "V", Kind: define.Gauge, Value: time.Duration(0), OTelName: "m"}`, "time.Duration"},
		{"define.Config{Name: \"V\", Value: A(\"\")}\ntype A = B\ntype B = string", "string"},
		{"define.Config{Name: \"V\", Value: A(0)}\ntype A = time.Duration", "time.Duration"},
	} {
		svc, err := parseService(writeDefinition(t, "var V = "+tc.decl))
		if !assert.NoError(err, tc.decl) {
			continue
		}
		ft := svc.features[0]
		if ft.kind == "Config" {
			c := buildConfig(svc, ft)
			assert.Equal(tc.want, c.Type, tc.decl)
			assert.True(c.Scalar, tc.decl)
		} else {
			assert.Equal(tc.want, buildMetric(svc, ft).ValueType, tc.decl)
		}
	}
}

// TestParseServiceAcceptsNilSlices pins that nil leaves Tags, Labels and Buckets unset, as omitting them does.
func TestParseServiceAcceptsNilSlices(t *testing.T) {
	assert := testarossa.For(t)
	for _, decl := range []string{
		`define.Function{Name: "F", Host: Hostname, Method: "GET", Route: "/f", Tags: nil, In: FIn{}, Out: FOut{}}`,
		`define.Web{Name: "F", Host: Hostname, Method: "GET", Route: "/f", Tags: nil}`,
		`define.Metric{Name: "F", Kind: define.Counter, Value: int(0), Labels: nil, OTelName: "m"}`,
		`define.Metric{Name: "F", Kind: define.Gauge, Value: int(0), Buckets: nil, OTelName: "m"}`,
	} {
		_, err := parseService(writeDefinition(t, "var F = "+decl+"\ntype FIn struct{}\ntype FOut struct{}\n"))
		assert.NoError(err, decl)
	}
}

// TestParseServiceRejectsMetricValues pins that a metric's value is numeric, and that a histogram has buckets, which
// the connector requires to describe it.
func TestParseServiceRejectsMetricValues(t *testing.T) {
	assert := testarossa.For(t)
	for _, tc := range []struct{ decl, want string }{
		{`define.Metric{Name: "M", Kind: define.Gauge, Value: ""}`, "Value field of M is string, which a metric does not record"},
		{`define.Metric{Name: "M", Kind: define.Counter, Value: string("")}`, "Value field of M is string, which a metric does not record"},
		{`define.Metric{Name: "M", Kind: define.Gauge, Value: true}`, "Value field of M is bool, which a metric does not record"},
		{`define.Metric{Name: "M", Kind: define.Gauge, Value: Millis(0)}` + "\ntype Millis float64", "Value field of M is Millis, which a metric does not record"},
		{`define.Metric{Name: "M", Kind: define.Gauge, Value: complex128(0)}`, "Value field of M is complex128, which a metric does not record"},
		{`define.Metric{Name: "M", Kind: define.Histogram, Value: float64(0)}`, "Buckets field of M is required for a histogram"},
		{`define.Metric{Name: "M", Kind: define.Histogram, Value: float64(0), Buckets: nil}`, "Buckets field of M is required for a histogram"},
		{`define.Metric{Name: "M", Kind: define.Histogram, Value: float64(0), Buckets: []float64{}}`, "Buckets field of M is required for a histogram"},
		{`define.Config{Name: "M", Value: 'x'}`, "type carrier"},
	} {
		_, err := parseService(writeDefinition(t, "var M = "+tc.decl))
		if assert.Error(err, tc.decl) {
			assert.Contains(err.Error(), tc.want, tc.decl)
		}
	}
}

// TestParseServiceValueConversions pins that a Value written as a call converts to a type: a predeclared type, a type
// of the api package, a qualified type, or a slice or map type, and not a function call or a pointer.
func TestParseServiceValueConversions(t *testing.T) {
	assert := testarossa.For(t)
	decls := "type P struct{ A int }\ntype Level int\nfunc zero() int { return 0 }\n"
	for _, tc := range []struct{ value, want string }{
		{"new(int)", "a call to new rather than a conversion to a type"},
		{"make([]int, 0)", "a call to make rather than a conversion to a type"},
		{"max(1, 2)", "a call to max rather than a conversion to a type"},
		{"zero()", "a call to zero rather than a conversion to a type"},
		{"(*P)(nil)", "a pointer: write a zero value of the type itself, such as P{}"},
		{"(int)(0)", "without the parentheses around its type"},
		{"int(0)", ""},
		{"Level(0)", ""},
		{"P{}", ""},
		{"time.Duration(0)", ""},
		{"[]int(nil)", ""},
		{"map[string]int(nil)", ""},
	} {
		decl := "var C = define.Config{Name: \"C\", Value: " + tc.value + "}"
		_, err := parseService(writeDefinition(t, decl+"\n"+decls))
		if tc.want == "" {
			assert.NoError(err, decl)
		} else if assert.Error(err, decl) {
			assert.Contains(err.Error(), tc.want, decl)
		}
	}
}

// TestParseServiceUnquotesLiterals pins that string literals are read as the compiler reads them: a raw string
// literally, an interpreted one unescaped, and a quote character inside the literal kept as part of the value.
func TestParseServiceUnquotesLiterals(t *testing.T) {
	assert := testarossa.For(t)
	dir := t.TempDir()
	src := "package svcapi\n\nimport \"github.com/microbus-io/fabric/define\"\n\n" +
		"const (\n" +
		"\tHostname    = `my.service`\n" +
		"\tName        = \"\\\"Quoted\\\"\"\n" +
		"\tVersion     = 1\n" +
		"\tDescription = \"Says \\\"hi\\\"\\nand bye\"\n" +
		")\n\n" +
		"var C = define.Config{Name: \"C\", Value: string(\"\"), Default: \"a\\\"b\", Validation: `str ^[a-z]+$`}\n"
	err := os.WriteFile(filepath.Join(dir, "definition.go"), []byte(src), 0o644)
	assert.NoError(err)
	svc, err := parseService(dir)
	if !assert.NoError(err) {
		return
	}
	c := buildConfig(svc, svc.features[0])
	assert.Expect(
		svc.hostname, "my.service",
		svc.name, `"Quoted"`,
		svc.description, "Says \"hi\"\nand bye",
		c.Default, `a"b`,
		c.Validation, `str ^[a-z]+$`,
	)
}

// TestParseServiceRequiresMetricKind pins that a metric must declare its kind.
func TestParseServiceRequiresMetricKind(t *testing.T) {
	assert := testarossa.For(t)
	_, err := parseService(writeDefinition(t, "var M = define.Metric{Name: \"M\", Value: int(0)}"))
	if assert.Error(err) {
		assert.Contains(err.Error(), "Kind field of M is required")
	}
}

// TestParseServiceRequiresMetricOTelName pins that a metric must declare its OpenTelemetry name, without which nothing
// can be recorded.
func TestParseServiceRequiresMetricOTelName(t *testing.T) {
	assert := testarossa.For(t)
	for _, name := range []string{"", `, OTelName: ""`} {
		_, err := parseService(writeDefinition(t, "var QueueDepth = define.Metric{Name: \"QueueDepth\", Kind: define.Gauge, Value: int(0)"+name+"}"))
		if assert.Error(err) {
			assert.Contains(err.Error(), "OTelName field of QueueDepth is required")
			assert.Contains(err.Error(), "myapplication_queue_depth")
		}
	}
}

// TestParseServiceFieldJSONNames pins the state key a task output is written under: the json tag's name, else the
// Go name, and none for a field encoding/json does not marshal.
func TestParseServiceFieldJSONNames(t *testing.T) {
	assert := testarossa.For(t)
	dir := writeDefinition(t, "type StepOut struct {\n"+
		"\tCountOut int `json:\"count,omitzero\"`\n"+
		"\tPlain    int\n"+
		"\tBare     int `json:\",omitzero\"`\n"+
		"\tOther    int `yaml:\"other\"`\n"+
		"\tSkipped  int `json:\"-\"`\n"+
		"\tDash     int `json:\"-,\"`\n"+
		"\thidden   int\n"+
		"}\n")
	svc, err := parseService(dir)
	if !assert.NoError(err) {
		return
	}
	got := map[string]string{}
	for _, f := range svc.structs["StepOut"].fields {
		got[f.goName] = f.jsonName
	}
	assert.Expect(
		got["CountOut"], "count",
		got["Plain"], "Plain",
		got["Bare"], "Bare",
		got["Other"], "Other",
		got["Skipped"], "",
		got["Dash"], "-",
		got["hidden"], "",
	)
}

// TestParseServiceRejectsStringOption pins that a task argument may not carry the json ",string" option, since the
// state holds each field as its bare value.
func TestParseServiceRejectsStringOption(t *testing.T) {
	assert := testarossa.For(t)
	for _, tc := range []struct{ in, out string }{
		{out: "\tCount int64 `json:\"count,omitzero,string\"`\n"},
		{in: "\tCount int64 `json:\"count,string\"`\n"},
	} {
		dir := writeDefinition(t, "var Step = define.Task{Name: \"Step\", Host: Hostname, Method: \"POST\", Route: \":428/step\", In: StepIn{}, Out: StepOut{}}\n"+
			"type StepIn struct {\n"+tc.in+"}\n"+
			"type StepOut struct {\n"+tc.out+"}\n")
		_, err := parseService(dir)
		if assert.Error(err, tc.in+tc.out) {
			assert.Contains(err.Error(), ",string")
		}
	}
}

// TestParseServiceOutputTags pins that a field of an Out struct may not be left out of the JSON when it is zero or empty,
// other than a pointer, which must be when it is nil. A field of an In struct or of a domain type may have either tag.
func TestParseServiceOutputTags(t *testing.T) {
	assert := testarossa.For(t)
	parse := func(kind, route, typ, tag string) error {
		_, err := parseService(writeDefinition(t, "var F = define."+kind+"{Name: \"F\", Host: Hostname, Method: \"POST\", Route: \""+route+"\", In: FIn{}, Out: FOut{}}\n"+
			"type FIn struct {\n\tA int `json:\"a,omitzero\"`\n\tP *int `json:\"p\"`\n}\n"+
			"type FOut struct {\n\tB "+typ+" `json:\""+tag+"\"`\n}\n"+
			"type Point struct {\n\tX int `json:\"x,omitzero\"`\n}\n"))
		return err
	}
	for kind, route := range map[string]string{
		"Function":      "/f",
		"OutboundEvent": ":417/f",
		"Task":          ":428/f",
		"Workflow":      ":428/f",
	} {
		for _, typ := range []string{"int", "Point", "[]*Point", "map[string]int"} {
			assert.NoError(parse(kind, route, typ, "b"), kind, typ)
			assert.NoError(parse(kind, route, typ, "b,case:ignore"), kind, typ)
			for _, tag := range []string{"b,omitzero", "b,omitempty", "b,case:ignore,omitzero", ",omitzero"} {
				err := parse(kind, route, typ, tag)
				if assert.Error(err, kind, typ, tag) {
					assert.Contains(err.Error(), "Out field B of F must not have omitzero or omitempty", kind, typ, tag)
				}
			}
		}
		assert.NoError(parse(kind, route, "*Point", "b,omitzero"), kind)
		for _, tag := range []string{"b", "b,omitempty", "b,omitzero,omitempty"} {
			err := parse(kind, route, "*Point", tag)
			if assert.Error(err, kind, tag) {
				assert.Contains(err.Error(), "Out field B of F is a pointer", kind, tag)
			}
		}
	}
	_, err := parseService(writeDefinition(t, "var F = define.Function{Name: \"F\", Host: Hostname, Method: \"GET\", Route: \"/f\", In: FIn{}, Out: FOut{}}\n"+
		"type FIn struct{}\ntype FOut struct {\n\tHTTPResponseBody *int `json:\"-\"`\n}\n"))
	assert.NoError(err)
}

// TestParseServiceRejectsEmbeddedArguments pins that the In or Out struct of a function, task, workflow or outbound
// event may not embed another struct, whose fields genservice does not flatten into the feature's arguments.
func TestParseServiceRejectsEmbeddedArguments(t *testing.T) {
	assert := testarossa.For(t)
	for _, tc := range []struct{ decl, in, out, want string }{
		{decl: `define.Workflow{Name: "F", Host: Hostname, Method: "GET", Route: ":428/f", In: FIn{}, Out: FOut{}}`, in: "\tCommon\n", want: "In struct FIn of F embeds Common"},
		{decl: `define.Task{Name: "F", Host: Hostname, Method: "POST", Route: ":428/f", In: FIn{}, Out: FOut{}}`, out: "\t*Common\n", want: "Out struct FOut of F embeds *Common"},
		{decl: `define.Function{Name: "F", Host: Hostname, Method: "GET", Route: "/f", In: FIn{}, Out: FOut{}}`, in: "\tCommon\n\tHello int\n", want: "In struct FIn of F embeds Common"},
		{decl: `define.OutboundEvent{Name: "F", Host: Hostname, Method: "POST", Route: ":417/f", In: FIn{}, Out: FOut{}}`, out: "\ttime.Time\n", want: "Out struct FOut of F embeds time.Time"},
	} {
		dir := writeDefinition(t, "var F = "+tc.decl+"\n"+
			"type Common struct {\n\tTenant string `json:\"tenant,omitzero\"`\n}\n"+
			"type FIn struct {\n"+tc.in+"}\n"+
			"type FOut struct {\n"+tc.out+"}\n")
		_, err := parseService(dir)
		if assert.Error(err, tc.decl) {
			assert.Contains(err.Error(), tc.want, tc.decl)
		}
	}
}

// TestParseServiceRequiresLocalCarriers pins that the In and Out of a function, task, workflow or outbound event are
// required, and must each be a literal of a struct declared in the api package. genservice reads only the declared
// fields of such a struct, so any other carrier would generate the feature without its inputs or outputs.
func TestParseServiceRequiresLocalCarriers(t *testing.T) {
	assert := testarossa.For(t)
	decls := "type FIn struct {\n\tHello int `json:\"hello,omitzero\"`\n}\n" +
		"type FOut struct{}\n" +
		"type Alias = FIn\n" +
		"type Defined FIn\n" +
		"type Number int\n" +
		"type Other struct{}\n"
	for _, tc := range []struct{ carriers, want string }{
		{"Out: FOut{}", "In of F is required"},
		{"In: FIn{}", "Out of F is required"},
		{"In: time.Time{}, Out: FOut{}", "In of F is time.Time{}, which is not declared in this api package"},
		{"In: FIn{}, Out: Alias{}", "Out of F is Alias, an alias of FIn"},
		{"In: Defined{}, Out: FOut{}", "In of F is Defined, a type defined as FIn"},
		{"In: Number(0), Out: FOut{}", "In of F must be a struct literal"},
		{"In: &FIn{}, Out: FOut{}", "In of F must be a struct literal"},
		{"In: FIn{}, Out: Missing{}", "Out of F is Missing, which is not declared in this api package"},
		{"In: Other{}, Out: FOut{}", "In of F is Other: name it FIn, after the feature"},
		{"In: FIn{}, Out: FIn{}", "Out of F is FIn: name it FOut, after the feature"},
	} {
		for _, kind := range []string{
			`define.Function{Name: "F", Host: Hostname, Method: "GET", Route: "/f", `,
			`define.Task{Name: "F", Host: Hostname, Method: "POST", Route: ":428/f", `,
			`define.Workflow{Name: "F", Host: Hostname, Method: "GET", Route: ":428/f", `,
			`define.OutboundEvent{Name: "F", Host: Hostname, Method: "POST", Route: ":417/f", `,
		} {
			decl := kind + tc.carriers + "}"
			_, err := parseService(writeDefinition(t, "var F = "+decl+"\n"+decls))
			if assert.Error(err, decl) {
				assert.Contains(err.Error(), tc.want, decl)
			}
		}
	}
	_, err := parseService(writeDefinition(t, "var F = define.Function{Name: \"F\", Host: Hostname, Method: \"GET\", Route: \"/f\", In: FIn{Hello: 1}, Out: FOut{}}\n"+decls))
	assert.NoError(err)
}

// TestParseServiceRejectsReservedParamNames pins that a field may not become a parameter whose name the generated
// code of its feature already declares, or that another of its fields becomes.
func TestParseServiceRejectsReservedParamNames(t *testing.T) {
	assert := testarossa.For(t)
	kinds := map[string]string{
		"Function":      `define.Function{Name: "F", Host: Hostname, Method: "GET", Route: "/f", In: FIn{}, Out: FOut{}}`,
		"Task":          `define.Task{Name: "F", Host: Hostname, Method: "POST", Route: ":428/f", In: FIn{}, Out: FOut{}}`,
		"Workflow":      `define.Workflow{Name: "F", Host: Hostname, Method: "GET", Route: ":428/f", In: FIn{}, Out: FOut{}}`,
		"OutboundEvent": `define.OutboundEvent{Name: "F", Host: Hostname, Method: "POST", Route: ":417/f", In: FIn{}, Out: FOut{}}`,
	}
	parse := func(kind, in, out string) error {
		body := "var F = " + kinds[kind] + "\n" +
			"type FIn struct {\n" + in + "}\n" +
			"type FOut struct {\n" + out + "}\n"
		_, err := parseService(writeDefinition(t, body))
		return err
	}
	for kind := range kinds {
		for _, name := range []string{"Ctx", "CTX", "Err", "Svc", "Error", "Errors", "T", "Assert", "Flow", "Status", "Yield"} {
			rejected := map[string]bool{"Flow": kind == "Task" || kind == "Workflow", "Status": kind == "Workflow", "Yield": kind == "Workflow"}
			want, ok := rejected[name]
			if !ok {
				want = true
			}
			field := "\t" + name + " int `json:\"a\"`\n"
			for _, side := range []string{"In", "Out"} {
				var err error
				if side == "In" {
					err = parse(kind, field, "")
				} else {
					err = parse(kind, "", field)
				}
				if want {
					if assert.Error(err, kind, side, name) {
						assert.Contains(err.Error(), side+" field "+name+" of F becomes the parameter "+lowerFirst(name), kind)
					}
				} else {
					assert.NoError(err, kind, side, name)
				}
			}
		}
		err := parse(kind, "\tX int `json:\"x,omitzero\"`\n", "\tX int `json:\"x\"`\n")
		if assert.Error(err, kind) {
			assert.Contains(err.Error(), "Out field X of F becomes the parameter x, as In field X does", kind)
		}
		err = parse(kind, "\tOK int `json:\"a,omitzero\"`\n\tOk int `json:\"b,omitzero\"`\n", "")
		if assert.Error(err, kind) {
			assert.Contains(err.Error(), "In field Ok of F becomes the parameter ok, as In field OK does", kind)
		}
		err = parse(kind, "\tX int `json:\"x,omitzero\"`\n", "\tXOut int `json:\"x\"`\n")
		assert.NoError(err, kind)
	}
}

// TestParseServiceRejectsReservedStateNames pins that a task or workflow argument may not map to a state field
// whose name the engine refuses to write.
func TestParseServiceRejectsReservedStateNames(t *testing.T) {
	assert := testarossa.For(t)
	for _, tag := range []string{"items+", "summary!", "order.items", "2nd", "-,"} {
		dir := writeDefinition(t, "var Flow = define.Workflow{Name: \"Flow\", Host: Hostname, Method: \"GET\", Route: \":428/flow\", In: FlowIn{}, Out: FlowOut{}}\n"+
			"type FlowIn struct{}\n"+
			"type FlowOut struct {\n\tValue string `json:\""+tag+"\"`\n}\n")
		_, err := parseService(dir)
		if assert.Error(err, tag) {
			assert.Contains(err.Error(), "state field")
		}
	}
}

// TestParseServiceRejectsUnmarshaledArguments pins that a task or workflow argument must marshal to JSON, since
// an unexported or json:"-" field cannot be carried in the state as an input or an output.
func TestParseServiceRejectsUnmarshaledArguments(t *testing.T) {
	assert := testarossa.For(t)
	for _, tc := range []struct{ in, out string }{
		{in: "\tSecret string `json:\"-\"`\n"},
		{in: "\tsecret string\n"},
		{out: "\tSecret string `json:\"-\"`\n"},
		{out: "\tsecret string\n"},
	} {
		dir := writeDefinition(t, "var Flow = define.Workflow{Name: \"Flow\", Host: Hostname, Method: \"GET\", Route: \":428/flow\", In: FlowIn{}, Out: FlowOut{}}\n"+
			"type FlowIn struct {\n"+tc.in+"}\n"+
			"type FlowOut struct {\n\tDone bool `json:\"done,omitzero\"`\n"+tc.out+"}\n")
		_, err := parseService(dir)
		if assert.Error(err, tc.in+tc.out) {
			assert.Contains(err.Error(), "cannot be carried in the state")
		}
	}
}

// TestParseServiceRequiresRouteAndMethod pins that a feature that subscribes to a route declares its route and an HTTP
// method, which every reader of definition.go takes as written rather than defaulting them.
func TestParseServiceRequiresRouteAndMethod(t *testing.T) {
	assert := testarossa.For(t)
	body := "type FIn struct{}\ntype FOut struct{}\n"
	for decl, want := range map[string]string{
		`var F = define.Function{Name: "F", Host: Hostname, Method: "POST", In: FIn{}, Out: FOut{}}`:                 "Route field of F is required",
		`var F = define.Function{Name: "F", Host: Hostname, Route: "/f", In: FIn{}, Out: FOut{}}`:                    "Method field of F must be an HTTP method",
		`var F = define.Function{Name: "F", Host: Hostname, Method: "POSTT", Route: "/f", In: FIn{}, Out: FOut{}}`:   "Method field of F must be an HTTP method",
		`var F = define.Function{Name: "F", Host: Hostname, Method: "CONNECT", Route: "/f", In: FIn{}, Out: FOut{}}`: "Method field of F must be an HTTP method other than CONNECT",
		`var F = define.Task{Name: "F", Host: Hostname, Route: ":428/f", In: FIn{}, Out: FOut{}}`:                    "Method field of F must be an HTTP method",
		`var F = define.Web{Name: "F", Host: Hostname, Method: "GET"}`:                                               "Route field of F is required",
	} {
		_, err := parseService(writeDefinition(t, decl+"\n"+body))
		if assert.Error(err, decl) {
			assert.Contains(err.Error(), want, decl)
		}
	}
	_, err := parseService(writeDefinition(t, `var F = define.Function{Name: "F", Host: Hostname, Method: "any", Route: "/f", In: FIn{}, Out: FOut{}}`+"\n"+body))
	assert.NoError(err)
}

// TestParseServiceRejectsInvalidRoutes pins that a route that fails the startup of the microservice is refused, and one
// that does not is accepted.
func TestParseServiceRejectsInvalidRoutes(t *testing.T) {
	assert := testarossa.For(t)
	for route, want := range map[string]string{
		"/compare/{name}/with/{name}":  "path argument 'name' is repeated",
		"/compare/{name}/{name...}":    "path argument 'name' is repeated",
		"/compare/{}/{path1}":          "must have a name",
		"/files/{...}":                 "must have a name",
		"/x{id}":                       "must span entire section",
		"/{path...}/edit":              "must end path",
		"/{Name}":                      "must be an identifier",
		"/compare?left={a}&right={a}":  "must not have a query or a fragment",
		"/page#top":                    "must not have a query or a fragment",
		"//all.hosts.all/x":            "invalid hostname",
		":65536/x":                     "must be between 0 and 65535",
		":port/x":                      "Route field of F is not valid",
		"/compare/{name}/with/{other}": "",
		"//other.host:1080/{path...}":  "",
		":0/any":                       "",
		"//root":                       "",
		"https://other.host/x":         "",
		"//my_route.xml/x":             "",
		"//*:435/{path...}":            "",
		"//*:443/x":                    "",
		"//*/x":                        "",
	} {
		_, err := parseService(writeDefinition(t, `var F = define.Web{Name: "F", Host: Hostname, Method: "GET", Route: "`+route+`"}`+"\n"))
		if want == "" {
			assert.NoError(err, route)
		} else if assert.Error(err, route) {
			assert.Contains(err.Error(), "Route field of F is not valid", route)
			assert.Contains(err.Error(), want, route)
		}
	}
}

// TestParseServiceRejectsUnusableFieldNames pins that a field may not become a parameter named after a Go keyword or
// a predeclared type or constant, and may not be unexported, while a predeclared function's name is allowed.
func TestParseServiceRejectsUnusableFieldNames(t *testing.T) {
	assert := testarossa.For(t)
	for in, want := range map[string]string{
		"\tType string `json:\"type,omitzero\"`\n":     "it is a Go keyword",
		"\tRange int `json:\"range,omitzero\"`\n":      "it is a Go keyword",
		"\tBool bool `json:\"bool,omitzero\"`\n":       "it is a predeclared Go name",
		"\tNil string `json:\"nil,omitzero\"`\n":       "it is a predeclared Go name",
		"\thidden string `json:\"hidden,omitzero\"`\n": "is unexported",
	} {
		body := `var F = define.Function{Name: "F", Host: Hostname, Method: "GET", Route: "/f", In: FIn{}, Out: FOut{}}` + "\n" +
			"type FIn struct {\n" + in + "}\ntype FOut struct{}\n"
		_, err := parseService(writeDefinition(t, body))
		if assert.Error(err, in) {
			assert.Contains(err.Error(), want, in)
		}
	}
	body := `var F = define.Function{Name: "F", Host: Hostname, Method: "GET", Route: "/f", In: FIn{}, Out: FOut{}}` + "\n" +
		"type FIn struct {\n\tMin int `json:\"min,omitzero\"`\n\tLen int `json:\"len,omitzero\"`\n}\ntype FOut struct{}\n"
	_, err := parseService(writeDefinition(t, body))
	assert.NoError(err, "a parameter may be named after a predeclared function")
}

// TestParseServiceRejectsTaggedMagicFields pins that a magic HTTP field of a function or an event is tagged json:"-",
// so that it is not also sent among the other arguments. The same name elsewhere is a field like any other.
func TestParseServiceRejectsTaggedMagicFields(t *testing.T) {
	assert := testarossa.For(t)
	parse := func(kind, in, out string) error {
		body := `var F = define.` + kind + `{Name: "F", Host: Hostname, Method: "POST", Route: "/f", In: FIn{}, Out: FOut{}}` + "\n" +
			"type FIn struct {\n" + in + "}\ntype FOut struct {\n" + out + "}\n"
		_, err := parseService(writeDefinition(t, body))
		return err
	}
	const (
		reqBody = "\tHTTPRequestBody []string"
		resBody = "\tHTTPResponseBody []string"
		status  = "\tHTTPStatusCode int"
		ignored = " `json:\"-\"`\n"
	)
	for _, kind := range []string{"Function", "OutboundEvent"} {
		assert.NoError(parse(kind, reqBody+ignored, resBody+ignored+status+ignored), kind)
		for _, tag := range []string{"\n", " `json:\"body,omitzero\"`\n", " `json:\",omitzero\"`\n", " `json:\"-,\"`\n", " `jsonschema:\"x\"`\n"} {
			for _, err := range []error{
				parse(kind, reqBody+tag, ""),
				parse(kind, "", resBody+tag),
				parse(kind, "", status+tag),
			} {
				if assert.Error(err, kind+tag) {
					assert.Contains(err.Error(), `must be tagged json:"-"`, kind+tag)
				}
			}
		}
	}
	assert.NoError(parse("Function", "\tHTTPStatusCode int `json:\"httpStatusCode\"`\n", ""))
	assert.NoError(parse("Task", "", "\tHTTPStatusCode int `json:\"httpStatusCode\"`\n"))
}

// TestParseServiceRejectsBodyOfBodilessMethod pins that a function takes an HTTPRequestBody only with a method that has
// a body, since the generated client would drop it.
func TestParseServiceRejectsBodyOfBodilessMethod(t *testing.T) {
	assert := testarossa.For(t)
	for method, ok := range map[string]bool{
		"POST": true, "PUT": true, "PATCH": true, "ANY": true,
		"GET": false, "DELETE": false, "HEAD": false, "OPTIONS": false, "TRACE": false,
	} {
		body := `var F = define.Function{Name: "F", Host: Hostname, Method: "` + method + `", Route: "/f", In: FIn{}, Out: FOut{}}` + "\n" +
			"type FIn struct {\n\tHTTPRequestBody string `json:\"-\"`\n}\ntype FOut struct {\n\tHTTPResponseBody string `json:\"-\"`\n}\n"
		_, err := parseService(writeDefinition(t, body))
		if ok {
			assert.NoError(err, method)
		} else if assert.Error(err, method) {
			assert.Contains(err.Error(), "magic field HTTPRequestBody of F is not sent with the method "+method)
		}
	}
}

// TestParseServiceRejectsArgumentNamedAsBodyField pins that no argument has the name of a field of the HTTPRequestBody,
// whether the type of the body is declared in the api package or in another.
func TestParseServiceRejectsArgumentNamedAsBodyField(t *testing.T) {
	assert := testarossa.For(t)
	root := t.TempDir()
	apiDir := filepath.Join(root, "svc", "svcapi")
	write := func(name string, src string) {
		path := filepath.Join(root, name)
		assert.NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		assert.NoError(os.WriteFile(path, []byte(src), 0o644))
	}
	otherOS := "windows"
	if runtime.GOOS == otherOS {
		otherOS = "linux"
	}
	write("go.mod", "module example.com/app\n")
	write("shared/shared.go", `package shared

import (
	"example.com/app/shared/base"
	clock "time"
)

type Item struct {
	base.Record
	Name string `+"`json:\"name,omitzero\"`"+`
	At   clock.Time `+"`json:\"at\"`"+`
}
`)
	write("shared/odd/odd.go", "package other\n\ntype Record struct {\n\tKey int `json:\"key\"`\n}\n")
	write("shared/unresolved.go", "package shared\n\nimport \"example.com/app/shared/odd\"\n\ntype Odd struct {\n\tother.Record\n}\n")
	t.Setenv("GOFLAGS", "-tags=custom")
	write("shared/z_ignored.go", "//go:build ignore\n\npackage main\n\ntype Item struct{}\n")
	write("shared/z_"+otherOS+".go", "package shared\n\ntype Item struct{}\n")
	write("shared/tag.go", "//go:build custom\n\npackage shared\n\ntype Plain struct {\n\tID int `json:\"id\"`\n}\n")
	write("shared/z_tag.go", "//go:build !custom\n\npackage shared\n\ntype Plain struct {\n\tKey int `json:\"key\"`\n}\n")
	write("shared/base/base.go", "package base\n\ntype Record struct {\n\tKey int `json:\"key\"`\n}\n")

	parse := func(kind string, body string, types string) error {
		write("svc/svcapi/definition.go", "package svcapi\n\nimport (\n\t\"net/url\"\n\n\t\"example.com/app/shared\"\n"+
			"\t\"github.com/microbus-io/fabric/define\"\n)\n\nconst Hostname = \"my.service\"\n\n"+
			"var F = define."+kind+"{Name: \"F\", Host: Hostname, Method: \"PUT\", Route: \"/f/{key}\", In: FIn{}, Out: FOut{}}\n"+
			"type FIn struct {\n\tKey int `json:\"key\"`\n\tHost string `json:\"Host\"`\n\tHTTPRequestBody "+body+" `json:\"-\"`\n}\n"+
			"type FOut struct{}\n"+types+"\n")
		_, err := parseService(apiDir)
		return err
	}
	const (
		withKey    = "type T struct {\n\tKey string `json:\"key\"`\n}\n"
		withoutKey = "type T struct {\n\tID int `json:\"id\"`\n\tKey int `json:\"-\"`\n\tkey int\n}\n"
	)
	for _, tc := range []struct{ name, body, types, arg string }{
		{"struct", "T", withKey, "key"},
		{"pointer", "*T", withKey, "key"},
		{"alias", "*A", withKey + "type A = B\ntype B T\n", "key"},
		{"generic", "*G[int]", "type G[X any] struct {\n\tKey X `json:\"key\"`\n}\n", "key"},
		{"embedded", "E", withKey + "type E struct {\n\t*T\n}\n", "key"},
		{"embedded_deeper", "E", withKey + "type D struct {\n\tT\n}\ntype E struct {\n\tD\n}\n", "key"},
		{"embedded_twice", "E", withKey + "type U T\ntype E struct {\n\tT\n\tU\n}\n", "key"},
		{"embedded_not_struct", "E", "type Host string\ntype E struct {\n\tHost\n}\n", "Host"},
		{"embedded_with_name", "E", withoutKey + "type E struct {\n\tT `json:\"key\"`\n}\n", "key"},
		{"another_package", "*shared.Item", "", "key"},
		{"alias_of_another_package", "Item", "type Item = shared.Item\n", "key"},
		{"standard_library", "url.URL", "", "Host"},
	} {
		for _, kind := range []string{"Function", "OutboundEvent"} {
			err := parse(kind, tc.body, tc.types)
			if assert.Error(err, tc.name) {
				assert.Contains(err.Error(), "argument "+tc.arg+" of F has the name of a field of its httpRequestBody", tc.name)
			}
		}
	}
	for _, tc := range []struct{ name, body, types string }{
		{"no_such_field", "*T", withoutKey},
		{"case_of_letters", "T", "type T struct {\n\tKEY int\n}\n"},
		{"list", "[]T", withKey},
		{"map", "map[string]T", withKey},
		{"any", "any", ""},
		{"nested", "N", withKey + "type N struct {\n\tT T `json:\"t\"`\n}\n"},
		{"embedded_under_its_name", "E", withKey + "type E struct {\n\tT `json:\"t\"`\n}\n"},
		{"embedded_unexported_not_struct", "E", "type key string\ntype E struct {\n\tkey\n}\n"},
		{"embedded_ignored", "E", withKey + "type E struct {\n\tT `json:\"-\"`\n}\n"},
		{"embeds_itself", "E", "type E struct {\n\t*E\n}\n"},
		{"name_not_suggested_by_path", "shared.Odd", ""},
		{"file_left_out_of_build", "shared.Plain", ""},
	} {
		assert.NoError(parse("Function", tc.body, tc.types), tc.name)
	}

	// The directory can be relative
	assert.Error(parse("Function", "*shared.Item", ""))
	t.Chdir(filepath.Join(root, "svc"))
	_, err := parseService("svcapi")
	if assert.Error(err) {
		assert.Contains(err.Error(), "argument key of F has the name of a field of its httpRequestBody")
	}
}

// TestParseServiceRejectsPathArgumentsOfTwoNames pins that routes that match the same paths name their arguments alike.
func TestParseServiceRejectsPathArgumentsOfTwoNames(t *testing.T) {
	assert := testarossa.For(t)
	parse := func(route1 string, route2 string) error {
		_, err := parseService(writeDefinition(t, `
var F = define.Web{Name: "F", Host: Hostname, Method: "GET", Route: "`+route1+`"}
var G = define.Web{Name: "G", Host: Hostname, Method: "PUT", Route: "`+route2+`"}`))
		return err
	}
	for _, routes := range [][2]string{
		{"/x/{a}", "/x/{b}"},
		{"/x/{a}", ":443/x/{b}"},
		{"/x/{a}", "//my.service/x/{b}"},
		{"/x/{a}", "/x/{b...}"},
		{"/x/{a}/y/{b}", "/x/{a}/y/{c}"},
	} {
		err := parse(routes[0], routes[1])
		if assert.Error(err, routes) {
			assert.Contains(err.Error(), "of F and G differ only in the names of their path arguments", routes)
		}
	}
	for _, routes := range [][2]string{
		{"/x/{a}", "/x/{a}"},
		{"/x/{a}", "/x/{a...}"},
		{"/x/{a}", "/y/{b}"},
		{"/x/{a}", ":444/x/{b}"},
		{"/x/{a}", "//other.host/x/{b}"},
		{"/x/{a}/y", "/x/{b}/z"},
	} {
		assert.NoError(parse(routes[0], routes[1]), routes)
	}
}

// TestParseServiceRejectsUnusableMetricLabels pins that a metric's label becomes a parameter of its recorder, so it is
// an identifier that is not a keyword or a name the recorder uses, listed once.
func TestParseServiceRejectsUnusableMetricLabels(t *testing.T) {
	assert := testarossa.For(t)
	for _, labels := range []string{`"type"`, `"http.method"`, `"value"`, `"ctx"`, `"float64"`, `"svcapi"`, `"a", "a"`} {
		body := `var M = define.Metric{Name: "M", Kind: define.Counter, Value: int(0), Labels: []string{` + labels + `}}`
		_, err := parseService(writeDefinition(t, body))
		if assert.Error(err, labels) {
			assert.Contains(err.Error(), "becomes a parameter of its recorder", labels)
		}
	}
	_, err := parseService(writeDefinition(t, `var M = define.Metric{Name: "M", Kind: define.Counter, OTelName: "m", Value: int(0), Labels: []string{"http_method", "status", "error", "len"}}`))
	assert.NoError(err)
}

// TestParseServiceRejectsOutboundEventSettings pins that an outbound event takes no claims, time budget or load
// balancing, which each sink sets on its inbound event.
func TestParseServiceRejectsOutboundEventSettings(t *testing.T) {
	assert := testarossa.For(t)
	for _, field := range []string{`RequiredClaims: "roles->'admin'"`, `TimeBudget: "5s"`, `LoadBalancing: define.None`} {
		body := `var OnX = define.OutboundEvent{Name: "OnX", Host: Hostname, Method: "POST", Route: ":417/on-x", ` + field + `, In: OnXIn{}, Out: OnXOut{}}` + "\n" +
			"type OnXIn struct{}\ntype OnXOut struct{}\n"
		_, err := parseService(writeDefinition(t, body))
		if assert.Error(err, field) {
			assert.Contains(err.Error(), "does not apply to an outbound event", field)
		}
	}
}

// TestParseServiceRejectsConfigCarriers pins that a config carries one of the scalar types it supports, or a type of
// the api package, and no other predeclared type.
func TestParseServiceRejectsConfigCarriers(t *testing.T) {
	assert := testarossa.For(t)
	for _, value := range []string{"int64(0)", "uint(0)", "float32(0)", "byte(0)", "rune(0)"} {
		_, err := parseService(writeDefinition(t, `var C = define.Config{Name: "C", Value: `+value+`}`))
		if assert.Error(err, value) {
			assert.Contains(err.Error(), "which a config does not carry", value)
		}
	}
	for _, value := range []string{"int(0)", "float64(0)", "string(\"\")", "bool(false)", "time.Duration(0)", "[]string{}"} {
		_, err := parseService(writeDefinition(t, `var C = define.Config{Name: "C", Value: `+value+`}`))
		assert.NoError(err, value)
	}
}

// TestParseServiceRejectsCommentEndInGodoc pins that a godoc, which is copied into a block comment, holds no */.
func TestParseServiceRejectsCommentEndInGodoc(t *testing.T) {
	assert := testarossa.For(t)
	body := "// C matches paths such as /a/*/b.\nvar C = define.Config{Name: \"C\", Value: string(\"\")}"
	_, err := parseService(writeDefinition(t, body))
	if assert.Error(err) {
		assert.Contains(err.Error(), "must not contain */")
	}
}

// TestParseServiceFieldTypes pins the types of In and Out fields that generated code can write, and how it writes them
// in the service package.
func TestParseServiceFieldTypes(t *testing.T) {
	assert := testarossa.For(t)
	for _, tc := range []struct{ typ, want string }{
		{"[32]byte", "[32]byte"},
		{"[0x1F]Item", "[31]svcapi.Item"},
		{"Page[Item]", "svcapi.Page[svcapi.Item]"},
		{"map[string]Pair[int, []Item]", "map[string]svcapi.Pair[int, []svcapi.Item]"},
		{"interface{}", "any"},
		{"interface{ Len() int }", ""},
		{"struct{ X int }", ""},
	} {
		svc, err := parseService(writeDefinition(t, `var F = define.Function{Name: "F", Host: Hostname, Method: "POST", Route: "/f", In: FIn{}, Out: FOut{}}`+
			"\ntype FIn struct{ V "+tc.typ+" }\ntype FOut struct{}\ntype Item struct{}\ntype Page[T any] struct{ Items []T }\ntype Pair[K comparable, V any] struct{}\n"))
		if tc.want == "" {
			if assert.Error(err, tc.typ) {
				assert.Contains(err.Error(), "declare it as a named type in the api package", tc.typ)
			}
			continue
		}
		if assert.NoError(err, tc.typ) {
			assert.Equal(tc.want, qualifyTypes(svc.fieldsOf("FIn")[0].typ, "svcapi"), tc.typ)
		}
	}
}

// TestManifestSubscriptionOptions pins that a workflow shows its claims, time budget and load balancing, as a function
// does.
func TestManifestSubscriptionOptions(t *testing.T) {
	assert := testarossa.For(t)
	svc, err := parseService(writeDefinition(t, `var F = define.Workflow{Name: "F", Host: Hostname, Method: "GET", Route: ":428/f", RequiredClaims: "roles->'admin'", TimeBudget: "5s", LoadBalancing: define.None, In: FIn{}, Out: FOut{}}`+
		"\ntype FIn struct{}\ntype FOut struct{}\n"))
	if !assert.NoError(err) {
		return
	}
	manifest, err := renderManifest(svc, "my.service/svc", "", "2026-01-01T00:00:00Z", nil)
	assert.NoError(err)
	assert.Contains(string(manifest), "    route: :428/f\n    loadBalancing: none\n    requiredClaims: roles->'admin'\n    timeBudget: 5s\n")
}

// TestManifestScalar pins that a value written to the manifest reads back as the same string.
func TestManifestScalar(t *testing.T) {
	assert := testarossa.For(t)
	for _, s := range []string{
		"#ffffff", "- a", ",x", "true", "100", "a: b", "plain text", "x\ty", "it's", " lead", "a #b", "*.env",
		"int [0,60]", `roles->'admin' || nick=="a` + "`" + `b"`, "null", "~", "@x", "{a}", "]x", "x:", `back\slash`,
		"one\ntwo", "one\n\n  two\n three", "\n  indented\nsecond", "  indented\nsecond", "\n\nsecond", "ends\n", "a\n \nb", "a\r\nb", "\tx\ny",
	} {
		var sb strings.Builder
		writeManifestKV(&sb, "", "v", s)
		var out struct {
			V string `yaml:"v"`
		}
		err := yaml.Unmarshal([]byte(sb.String()), &out)
		if assert.NoError(err, s) {
			assert.Equal(s, out.V, sb.String())
		}
	}
	assert.Equal("plain text", manifestScalar("plain text"))
	assert.Equal(`"#ffffff"`, manifestScalar("#ffffff"))
}
