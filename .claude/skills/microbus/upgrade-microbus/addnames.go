/*
Command addnames adds a Name field, set to the name of its var, to every define.* declaration in the definition.go
file of each api package, <x>api/definition.go, under the directories it is given, or under the current directory. A
declaration that already has a Name is left as it is, so a second run changes nothing. It skips vendor directories and
directories whose name starts with a dot, and symbolic links. It writes nothing unless every file converts.

	go run ./.claude/skills/microbus/upgrade-microbus/addnames.go .
*/
package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// defineKinds are the define.* types that declare a feature.
var defineKinds = map[string]bool{
	"Function": true, "Web": true, "Task": true, "Workflow": true,
	"OutboundEvent": true, "InboundEvent": true, "Config": true, "Metric": true, "Ticker": true,
}

func main() {
	roots := os.Args[1:]
	if len(roots) == 0 {
		roots = []string{"."}
	}
	written, err := run(roots)
	for _, path := range written {
		fmt.Printf("addnames: wrote %s\n", path)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "addnames: %v\n", err)
		os.Exit(1)
	}
}

// change is the new content of a file.
type change struct {
	path string
	perm fs.FileMode
	out  []byte
}

// run converts the api packages' definition.go files under the roots and returns the paths it wrote. It converts
// every file before it writes any, and writes nothing if one fails.
func run(roots []string) (written []string, err error) {
	var changes []change
	var failures []string
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path != root && (d.Name() == "vendor" || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Name() != "definition.go" || !strings.HasSuffix(filepath.Base(filepath.Dir(path)), "api") {
				return nil
			}
			if !d.Type().IsRegular() {
				// A symbolic link can lead outside the project
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out, err := addNames(src)
			if err != nil {
				failures = append(failures, fmt.Sprintf("%s: %v", path, err))
				return nil
			}
			if !bytes.Equal(out, src) {
				changes = append(changes, change{path: path, perm: d.Type().Perm() | 0o644, out: out})
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(failures) > 0 {
		return nil, fmt.Errorf("nothing written; fix these files and run again:\n%s", strings.Join(failures, "\n"))
	}
	for _, c := range changes {
		err := os.WriteFile(c.path, c.out, c.perm)
		if err != nil {
			return written, err
		}
		written = append(written, c.path)
	}
	return written, nil
}

// insertion is text to insert at an offset of the source.
type insertion struct {
	offset int
	text   string
}

// addNames returns the source with a Name field added to every define.* declaration that has none. It returns an
// error, rather than a changed source, if the result would leave a declaration without its Name or change any string
// literal other than adding the names.
func addNames(src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "definition.go", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	targets := unnamed(f)
	if len(targets) == 0 {
		return src, nil
	}
	var inserts []insertion
	var added []string
	for _, t := range targets {
		field := "Name: " + strconv.Quote(t.name) + ","
		added = append(added, strconv.Quote(t.name))
		lbrace := fset.Position(t.lit.Lbrace)
		rbrace := fset.Position(t.lit.Rbrace)
		switch {
		case len(t.lit.Elts) > 0 && fset.Position(t.lit.Elts[0].Pos()).Line == lbrace.Line:
			// The first field starts on the line of the brace, so the name goes right before it
			inserts = append(inserts, insertion{offset: lbrace.Offset + 1, text: field + " "})
		case lbrace.Line != rbrace.Line:
			// The field goes on a line of its own, first; gofmt indents it
			eol := bytes.IndexByte(src[lbrace.Offset:], '\n')
			inserts = append(inserts, insertion{offset: lbrace.Offset + eol + 1, text: field + "\n"})
		default:
			inserts = append(inserts, insertion{offset: lbrace.Offset + 1, text: strings.TrimSuffix(field, ",")})
		}
	}
	slices.SortFunc(inserts, func(a, b insertion) int { return b.offset - a.offset })
	out := slices.Clone(src)
	for _, ins := range inserts {
		out = slices.Insert(out, ins.offset, []byte(ins.text)...)
	}
	formatted, err := format.Source(out)
	if err != nil {
		return nil, err
	}

	// Check the result before it is written
	outFile, err := parser.ParseFile(token.NewFileSet(), "definition.go", formatted, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	if left := unnamed(outFile); len(left) > 0 {
		return nil, fmt.Errorf("could not add Name to %s; add it by hand", left[0].name)
	}
	want := append(stringLiterals(f), added...)
	got := stringLiterals(outFile)
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(want, got) {
		return nil, fmt.Errorf("adding Name would change other string literals; add it by hand")
	}
	return formatted, nil
}

// target is a define.* declaration without a Name.
type target struct {
	name string
	lit  *ast.CompositeLit
}

// unnamed returns the define.* declarations of the file that have no Name.
func unnamed(f *ast.File) []target {
	defineName := ""
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if path != "github.com/microbus-io/fabric/define" {
			continue
		}
		defineName = "define"
		if imp.Name != nil {
			defineName = imp.Name.Name
		}
	}
	if defineName == "" || defineName == "_" || defineName == "." {
		return nil
	}
	var targets []target
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 {
				continue
			}
			cl, ok := vs.Values[0].(*ast.CompositeLit)
			if !ok {
				continue
			}
			sel, ok := cl.Type.(*ast.SelectorExpr)
			if !ok {
				continue
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || pkg.Name != defineName || !defineKinds[sel.Sel.Name] || hasName(cl) {
				continue
			}
			targets = append(targets, target{name: vs.Names[0].Name, lit: cl})
		}
	}
	return targets
}

// stringLiterals returns the source text of every string literal in the file.
func stringLiterals(f *ast.File) []string {
	var lits []string
	ast.Inspect(f, func(n ast.Node) bool {
		if bl, ok := n.(*ast.BasicLit); ok && bl.Kind == token.STRING {
			lits = append(lits, bl.Value)
		}
		return true
	})
	return lits
}

// hasName reports whether a composite literal sets a Name field.
func hasName(cl *ast.CompositeLit) bool {
	for _, elt := range cl.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if ok && key.Name == "Name" {
			return true
		}
	}
	return false
}
