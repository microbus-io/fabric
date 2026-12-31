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
Genopenapispecs converts an OpenAPI 3 document into a simpler JSON, from which a coding agent creates a microservice that
wraps the remote API. It reads the document from stdin, as JSON or YAML, and writes the result to stdout.

Usage:

	genopenapispecs [-base-url URL] < openapi.json > openapispecs.json

The result holds the operations of the API, each marked as a function or a web handler, its types, its base URL and its
authentication scheme. Cookie parameters are left out. An operation is a web handler if its request or response declares
a body without a usable JSON schema.

The base URL is that of the first server of the document, unless you set -base-url. If the base URL is not absolute,
genopenapispecs prints a warning to stderr, and you should run it again with -base-url. A document that declares no
operations, or is not in version 3 of OpenAPI, such as one of Swagger 2.0, is an error.

Genopenapispecs does not access the network, so download the document first.
*/
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
)

func main() {
	baseURL := flag.String("base-url", "", "remote API base URL (default from the document's servers)")
	flag.Parse()

	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "genopenapispecs:", err)
		os.Exit(1)
	}

	err = run(raw, *baseURL, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "genopenapispecs:", err)
		os.Exit(1)
	}
}

// run parses the OpenAPI document in raw, applies the base-URL override, writes
// the resulting specs JSON to stdout, and warns on stderr when the resolved
// remote API base URL is not absolute.
func run(raw []byte, baseURL string, stdout, stderr io.Writer) error {
	doc, err := parseDocument(raw)
	if err != nil {
		return err
	}

	specs, err := buildSpecs(doc, baseURL)
	if err != nil {
		return err
	}

	if !isAbsoluteURL(specs.Remote.BaseURL) {
		fmt.Fprintf(stderr, "genopenapispecs: warning: remote API base URL %q is not absolute; "+
			"pass -base-url to set the real API origin\n", specs.Remote.BaseURL)
	}

	encoded, err := specs.encode()
	if err != nil {
		return err
	}
	_, err = stdout.Write(encoded)
	return err
}
