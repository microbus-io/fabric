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
	"embed"
	"strings"
	"text/template"
)

// templatesFS holds a template for each generated Go file (client.txt, intermediate.txt, mock.txt and mock_test.txt)
// and for what is scaffolded into the hand-written ones (service_handler.txt and service_test.txt).
//
//go:embed templates/*.txt
var templatesFS embed.FS

// clientTemplate is the parsed set of all templates, each executed by its base name, such as "client.txt".
var clientTemplate = template.Must(template.New("genservice").Funcs(template.FuncMap{
	"join":   strings.Join,
	"pascal": pascalCase,
	"snake":  snakeCase,
}).ParseFS(templatesFS, "templates/*.txt"))
