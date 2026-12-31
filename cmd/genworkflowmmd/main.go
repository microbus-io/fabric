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

/*
Genworkflowmmd draws each workflow of a microservice as a Mermaid diagram, and writes it to a file in the directory of the
microservice. The file is named after the workflow in uppercase, such as PROCESSORDER.mmd for ProcessOrder.

Usage:

	genworkflowmmd [-path <dir>] [-keep-tmp]

The path is the directory of the microservice, which is the current one by default. A workflow is a method of the Service
with this signature:

	func (svc *Service) ProcessOrder(ctx context.Context) (graph *workflow.Graph, err error)

To obtain the graphs, genworkflowmmd calls these methods from a program that it generates, without starting up the
microservice. It generates the program in a new subdirectory of the microservice, whose name starts with
tmp-genworkflowmmd-, and deletes that subdirectory afterward. If you set -keep-tmp, it prints the path of the subdirectory
instead.
A workflow that runs as a subgraph is shown as a single node.
*/
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

func main() {
	var (
		path    = flag.String("path", ".", "directory containing the microservice source files")
		keepTmp = flag.Bool("keep-tmp", false, "do not delete the generated program after running, and print its path (for debugging)")
	)
	flag.Parse()

	err := run(*path, *keepTmp)
	if err != nil {
		fmt.Fprintln(os.Stderr, "genworkflowmmd:", err)
		os.Exit(1)
	}
}

func run(path string, keepTmp bool) error {
	dir, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve --path: %w", err)
	}

	workflows, err := scanWorkflows(dir)
	if err != nil {
		return fmt.Errorf("scan workflows: %w", err)
	}
	if len(workflows) == 0 {
		fmt.Println("no workflow graph endpoints found in", dir)
		return nil
	}

	pkgName, err := packageName(dir)
	if err != nil {
		return fmt.Errorf("read package name: %w", err)
	}

	importPath, err := importPathOf(dir)
	if err != nil {
		return fmt.Errorf("resolve import path: %w", err)
	}

	// Inside the microservice, so that the program builds in its module
	tmpDir, err := os.MkdirTemp(dir, "tmp-genworkflowmmd-")
	if err != nil {
		return fmt.Errorf("create tmp dir: %w", err)
	}
	if keepTmp {
		fmt.Println("keeping", tmpDir)
	} else {
		defer os.RemoveAll(tmpDir)
	}

	src, err := generateMain(importPath, pkgName, dir, workflows)
	if err != nil {
		return fmt.Errorf("generate main.go: %w", err)
	}
	mainGo := filepath.Join(tmpDir, "main.go")
	err = os.WriteFile(mainGo, src, 0o644)
	if err != nil {
		return fmt.Errorf("write %s: %w", mainGo, err)
	}

	cmd := exec.Command("go", "run", mainGo)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	if err != nil {
		return fmt.Errorf("go run %s: %w", mainGo, err)
	}
	return nil
}
