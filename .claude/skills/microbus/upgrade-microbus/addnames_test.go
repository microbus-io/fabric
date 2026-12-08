package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Run from this directory with: go test addnames.go addnames_test.go
func TestAddNames(t *testing.T) {
	src := `package myapi

import (
	"github.com/microbus-io/fabric/define"
)

// Hostname is the default hostname of the microservice.
const Hostname = "my.service"

// Hello says hello.
var Hello = define.Function{ // MARKER: Hello
	// The route is on the default port
	Host:   Hostname,
	Method: "GET",
	Route:  "/hello",
	In:     HelloIn{},
	Out:    HelloOut{},
}

var (
	// Tick ticks.
	Tick = define.Ticker{Interval: "1m"}

	// Empty is a config with no fields.
	Empty = define.Config{}

	// Named already has a name.
	Named = define.Web{
		Name:   "Named",
		Host:   Hostname,
		Method: "GET",
		Route:  "/named",
	}
)

// NotAFeature is not a define literal.
var NotAFeature = struct{ Name string }{}
`
	want := `package myapi

import (
	"github.com/microbus-io/fabric/define"
)

// Hostname is the default hostname of the microservice.
const Hostname = "my.service"

// Hello says hello.
var Hello = define.Function{ // MARKER: Hello
	Name: "Hello",
	// The route is on the default port
	Host:   Hostname,
	Method: "GET",
	Route:  "/hello",
	In:     HelloIn{},
	Out:    HelloOut{},
}

var (
	// Tick ticks.
	Tick = define.Ticker{Name: "Tick", Interval: "1m"}

	// Empty is a config with no fields.
	Empty = define.Config{Name: "Empty"}

	// Named already has a name.
	Named = define.Web{
		Name:   "Named",
		Host:   Hostname,
		Method: "GET",
		Route:  "/named",
	}
)

// NotAFeature is not a define literal.
var NotAFeature = struct{ Name string }{}
`
	out, err := addNames([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}

	// A second run changes nothing
	again, err := addNames(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(out) {
		t.Fatalf("second run changed the source:\n%s", again)
	}
}

func TestAddNames_AliasedImport(t *testing.T) {
	src := `package myapi

import d "github.com/microbus-io/fabric/define"

var Hello = d.Function{
	Method: "GET",
}

var Other = define.Function{}
`
	want := `package myapi

import d "github.com/microbus-io/fabric/define"

var Hello = d.Function{
	Name:   "Hello",
	Method: "GET",
}

var Other = define.Function{}
`
	out, err := addNames([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestAddNames_NoDefineImport(t *testing.T) {
	src := `package myapi

var Hello = define.Function{}
`
	out, err := addNames([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != src {
		t.Fatalf("changed a file that does not import define:\n%s", out)
	}
}

func TestAddNames_RawStringOnBraceLine(t *testing.T) {
	src := "package myapi\n\nimport \"github.com/microbus-io/fabric/define\"\n\n" +
		"var Cfg = define.Config{Default: `line1\nline2`,\n\tValue: string(\"\"),\n}\n"
	want := "package myapi\n\nimport \"github.com/microbus-io/fabric/define\"\n\n" +
		"var Cfg = define.Config{Name: \"Cfg\", Default: `line1\nline2`,\n\tValue: string(\"\"),\n}\n"
	out, err := addNames([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestAddNames_RefusesToChangeStrings(t *testing.T) {
	// A block comment that spans the line of the brace would receive the name, so the program refuses
	src := "package myapi\n\nimport \"github.com/microbus-io/fabric/define\"\n\n" +
		"var Cfg = define.Config{ /* a\nb */\n\tDefault: \"x\",\n}\n"
	_, err := addNames([]byte(src))
	if err == nil {
		t.Fatal("expected an error")
	}
}

func TestRun_ScopeAndAllOrNothing(t *testing.T) {
	valid := "package myapi\n\nimport \"github.com/microbus-io/fabric/define\"\n\nvar Tick = define.Ticker{Interval: \"1m\"}\n"
	malformed := "package myapi\n\nvar Tick = \n"
	write := func(t *testing.T, path, content string) {
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		if err != nil {
			t.Fatal(err)
		}
		err = os.WriteFile(path, []byte(content), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}
	read := func(t *testing.T, path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// A definition.go outside an api package is not converted, even if it does not parse
	root := t.TempDir()
	write(t, filepath.Join(root, "my", "myapi", "definition.go"), valid)
	write(t, filepath.Join(root, "my", "testdata", "definition.go"), malformed)
	written, err := run([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	if len(written) != 1 || !strings.Contains(read(t, filepath.Join(root, "my", "myapi", "definition.go")), `Name: "Tick"`) {
		t.Fatalf("wrote %v", written)
	}
	if read(t, filepath.Join(root, "my", "testdata", "definition.go")) != malformed {
		t.Fatal("converted a file outside an api package")
	}

	// A file that fails stops every file from being written
	root = t.TempDir()
	write(t, filepath.Join(root, "a", "aapi", "definition.go"), valid)
	write(t, filepath.Join(root, "b", "bapi", "definition.go"), malformed)
	written, err = run([]string{root})
	if err == nil {
		t.Fatal("expected an error")
	}
	if len(written) != 0 || read(t, filepath.Join(root, "a", "aapi", "definition.go")) != valid {
		t.Fatal("wrote a file although another failed")
	}
}

func TestRun_SkipsSymbolicLinks(t *testing.T) {
	valid := "package myapi\n\nimport \"github.com/microbus-io/fabric/define\"\n\nvar Tick = define.Ticker{Interval: \"1m\"}\n"
	outside := filepath.Join(t.TempDir(), "definition.go")
	err := os.WriteFile(outside, []byte(valid), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	err = os.MkdirAll(filepath.Join(root, "my", "myapi"), 0o755)
	if err != nil {
		t.Fatal(err)
	}
	err = os.Symlink(outside, filepath.Join(root, "my", "myapi", "definition.go"))
	if err != nil {
		t.Skip("symbolic links not supported:", err)
	}
	written, err := run([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(outside)
	if len(written) != 0 || string(b) != valid {
		t.Fatal("converted a file through a symbolic link")
	}
}
