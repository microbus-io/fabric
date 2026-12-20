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

// Package main is a fixture of an application with code that runs as a microservice outside its directory.
package main

import (
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/cmd/gencreds/testdata/appmain/setup"
	"github.com/microbus-io/fabric/cmd/gencreds/testdata/kitchen"
	"github.com/microbus-io/fabric/cmd/gencreds/testdata/weird"
	"github.com/microbus-io/fabric/coreservices/configurator"
)

func main() {
	app := application.New()
	app.Add(configurator.NewService())
	app.Add(
		weird.NewService(),
		kitchen.NewService().Init(setup.Kitchen),
	)
	_ = app
}
