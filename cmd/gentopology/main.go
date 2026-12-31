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
Gentopology draws the topology of an application as a Mermaid diagram, which it derives from the code of the application.
The diagram shows which microservices call each other or listen to each other's events, which use a SQL database or Python,
which call external hosts, and where requests enter the application. It highlights the microservices that have endpoints on
port 666, the trust roots.

Usage:

	gentopology --bundle main/main.go [--out <file>] [--check]

The diagram is written to topology.mmd in the directory of main.go, unless you set --out. With --check, gentopology writes
nothing, and exits with code 2 if the file is missing or out of date, which suits CI. It exits with code 1 on an error.

The diagram names the external host that a microservice calls only if its code has the URLs of exactly one. Otherwise, it
says "various".
*/
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

// errCheckDiff is returned by run when --check finds the existing topology
// file differs from what the source-driven scan would produce. main translates
// it to exit code 2 so CI can distinguish a drift detection from arbitrary
// failures.
var errCheckDiff = errors.New("regeneration would change the topology file")

func main() {
	bundle := flag.String("bundle", "", "path to the main.go of the application")
	out := flag.String("out", "", "path for the topology .mmd file (default: <bundle dir>/topology.mmd)")
	check := flag.Bool("check", false, "exit nonzero if regeneration would change the file")
	flag.Parse()

	if *bundle == "" {
		fmt.Fprintln(os.Stderr, "gentopology: --bundle is required")
		os.Exit(1)
	}

	outPath := *out
	if outPath == "" {
		abs, _ := filepath.Abs(*bundle)
		outPath = filepath.Join(filepath.Dir(abs), "topology.mmd")
	}

	cfg := config{
		bundle: *bundle,
		out:    outPath,
		check:  *check,
	}
	err := run(cfg)
	switch {
	case err == nil:
		return
	case errors.Is(err, errCheckDiff):
		fmt.Fprintln(os.Stderr, "gentopology:", err)
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stderr, "gentopology:", err)
		os.Exit(1)
	}
}

// config holds resolved CLI flags. Single-arg form lets tests drive run()
// without exec'ing the binary.
type config struct {
	bundle string
	out    string
	check  bool
}

func run(cfg config) error {
	services, err := resolveBundle(cfg.bundle)
	if err != nil {
		return fmt.Errorf("resolve the application: %w", err)
	}
	scanned, err := scanAll(services)
	if err != nil {
		return err
	}
	got := renderMermaid(scanned)

	if cfg.check {
		existing, err := os.ReadFile(cfg.out)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if !bytes.Equal(existing, got) {
			return fmt.Errorf("%w: %s", errCheckDiff, cfg.out)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(cfg.out), 0o755); err != nil {
		return err
	}
	return os.WriteFile(cfg.out, got, 0o644)
}
