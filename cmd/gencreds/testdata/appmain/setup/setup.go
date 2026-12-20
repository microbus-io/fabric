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

// Package setup calls endpoints of weird that the code of kitchen itself does not.
package setup

import (
	"context"

	"github.com/microbus-io/fabric/cmd/gencreds/testdata/kitchen"
	"github.com/microbus-io/fabric/cmd/gencreds/testdata/weird/weirdapi"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/service"
)

// Calls are the calls that the test makes as kitchen, once Kitchen sets them up.
var Calls map[string]func(ctx context.Context) error

// Kitchen initializes kitchen. It makes the calls of the functions below with kitchen, which makes their calls calls of
// kitchen, and keeps them for the test to run.
func Kitchen(svc *kitchen.Service) error {
	Calls = map[string]func(ctx context.Context) error{
		"named":  func(ctx context.Context) error { return Named(ctx, svc) },
		"shared": func(ctx context.Context) error { return Shared(ctx, svc) },
		"declared": func(ctx context.Context) error {
			return Declared(ctx, svc, "POST", "https://weird.fixture:444/internal")
		},
		"undeclared": func(ctx context.Context) error {
			return Declared(ctx, svc, "GET", "https://weird.fixture/greedy/x")
		},
	}
	return nil
}

// Named names the microservice that it runs as.
func Named(ctx context.Context, svc *kitchen.Service) error {
	return weirdapi.NewClient(svc).UpperCasePath(ctx)
}

// Shared runs as any microservice that calls it.
func Shared(ctx context.Context, svc service.Publisher) error {
	return weirdapi.NewClient(svc).AnyMethod(ctx)
}

// Declared calls a URL that is known only at run time, which may be only the one that it grants.
func Declared(ctx context.Context, svc service.Publisher, method string, url string) error {
	_, err := svc.Request(ctx, pub.Method(method), pub.URL(url), pub.GrantURL("POST https://weird.fixture:444/internal"))
	return err
}
