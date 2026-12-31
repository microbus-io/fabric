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

package bundle

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/microbus-io/testarossa"
)

// testdataPath is the import path of the fixtures.
const testdataPath = "github.com/microbus-io/fabric/cmd/internal/bundle/testdata"

// appCase is an application of the fixtures alpha and beta, whose files import them as FIX/alpha, and each other as
// CASE/path. A line that ends with a comment that starts with WARN must have a warning, which contains the rest of the
// comment, and no other line of the case may have one.
type appCase struct {
	name   string
	files  map[string]string // by path in the case, where main.go is the application
	grants []string          // "host: KIND HOST METHOD ROUTE" of each call but those of intermediate.go
}

// mainGo is the application of most cases: alpha and beta, set up by the functions below it.
const mainGo = `package main

import (
	"context"

	"FIX/alpha"
	"FIX/beta"
	"github.com/microbus-io/fabric/application"
)

var _ context.Context

func main() {
	a := alpha.NewService()
	b := beta.NewService()
	a.SetOnStartup(func(ctx context.Context) error { return startAlpha(ctx, a) })
	b.SetOnStartup(func(ctx context.Context) error { return startBeta(ctx, b) })
	app := application.New()
	app.Add(a, b)
	_ = app.Run()
}
`

func TestResolve_Cases(t *testing.T) {
	t.Parallel()

	cases := []appCase{
		{
			name: "a function that takes the microservice by its type",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return betaapi.NewClient(svc).Save(ctx, "x") }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`},
			grants: []string{"alpha.fixture: PUB beta.fixture POST :444/save"},
		},
		{
			name: "a shared function that one of the microservices calls",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.Save(ctx, svc) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
func Save(ctx context.Context, svc service.Publisher) error { return betaapi.NewClient(svc).Save(ctx, "x") }
`,
			},
			grants: []string{"alpha.fixture: PUB beta.fixture POST :444/save"},
		},
		{
			name: "a shared function that both microservices call",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.Save(ctx, svc) }
func startBeta(ctx context.Context, svc *beta.Service) error { return shared.Save(ctx, svc) }
`,
				"shared/shared.go": sharedGo + `
func Save(ctx context.Context, svc service.Publisher) error { return betaapi.NewClient(svc).Save(ctx, "x") }
`,
			},
			grants: []string{
				"alpha.fixture: PUB beta.fixture POST :444/save",
				"beta.fixture: PUB beta.fixture POST :444/save",
			},
		},
		{
			name: "a shared function that passes what it is given to another",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.Outer(ctx, svc) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
func Outer(ctx context.Context, svc service.Publisher) error { return inner(ctx, svc) }
func inner(ctx context.Context, bus service.Publisher) error { return betaapi.NewClient(bus).Save(ctx, "x") }
`,
			},
			grants: []string{"alpha.fixture: PUB beta.fixture POST :444/save"},
		},
		{
			name: "a microservice from a map",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	all := map[string]service.Publisher{"a": svc}
	return shared.Save(ctx, all["a"]) // WARN: the calls that Save makes with the microservice that it is given may be refused
}
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
func Save(ctx context.Context, svc service.Publisher) error { return betaapi.NewClient(svc).Save(ctx, "x") }
`,
			},
		},
		{
			name: "a shared function that is used as a value",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	save := shared.Save // WARN: it is used as a value
	return save(ctx, svc)
}
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
func Save(ctx context.Context, svc service.Publisher) error { return betaapi.NewClient(svc).Save(ctx, "x") }
`,
			},
		},
		{
			name: "a parameter that the function sets",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.Save(ctx, svc) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
var Default service.Publisher

func Save(ctx context.Context, svc service.Publisher) error {
	if svc == nil {
		svc = Default
	}
	return betaapi.NewClient(svc).Save(ctx, "x") // WARN: the code does not show the microservice that makes it
}
`,
			},
		},
		{
			name: "a package variable",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { shared.Bus = svc; return shared.Save(ctx) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
var Bus service.Publisher

func Save(ctx context.Context) error { return betaapi.NewClient(Bus).Save(ctx, "x") } // WARN
`,
			},
		},
		{
			name: "the trust root port by a type",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error {
	_, err := alphaapi.NewClient(svc).Mint(ctx, nil)
	return err
}
`},
			grants: []string{"beta.fixture: PUB alpha.fixture ANY :666/mint"},
		},
		{
			name: "the trust root port of a host that is not a literal",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error {
	_, _ = alphaapi.NewClient(svc).ForHost("gamma.fixture").Mint(ctx, nil)
	_, err := alphaapi.NewClient(svc).ForHost(hostOf(ctx)).Mint(ctx, nil) // WARN: the host that ForHost sets is not a literal
	return err
}
func hostOf(ctx context.Context) string { return "delta.fixture" }
`},
			grants: []string{"beta.fixture: PUB alpha.fixture@gamma.fixture ANY :666/mint"},
		},
		{
			name: "the trust root port through a parameter",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error { return shared.Mint(ctx, svc) }
`,
				"shared/shared.go": sharedGo + `
func Mint(ctx context.Context, svc service.Publisher) error {
	_, err := alphaapi.NewClient(svc).Mint(ctx, nil) // WARN: granting beta.fixture nothing for this call to the trust root port
	return err
}
`,
			},
		},
		{
			name: "a client that is kept",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	client := betaapi.NewClient(svc) // WARN: granting every endpoint of
	return client.Save(ctx, "x")
}
func startBeta(ctx context.Context, svc *beta.Service) error {
	client := alphaapi.NewClient(svc) // WARN: except on the trust root port: Mint
	_, err := client.Load(ctx, "x")
	return err
}
`},
			grants: []string{
				"alpha.fixture: PUB beta.fixture POST :444/save",
				"beta.fixture: PUB alpha.fixture GET :444/load",
			},
		},
		{
			name: "methods of a client that are kept",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	with := betaapi.NewClient(svc).ForHost("gamma.fixture").WithOptions // WARN: on gamma.fixture, because
	return with().Save(ctx, "x")
}
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`},
			grants: []string{"alpha.fixture: PUB beta.fixture@gamma.fixture POST :444/save"},
		},
		{
			name: "a method that sets the host of a client that is kept",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	client := betaapi.NewClient(svc).ForHost("gamma.fixture") // WARN: on any hostname, because
	on := client.ForHost
	return on("delta.fixture").Save(ctx, "x")
}
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`},
			grants: []string{"alpha.fixture: PUB beta.fixture@* POST :444/save"},
		},
		{
			name: "a client for another host that is kept",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	client := betaapi.NewClient(svc).ForHost("gamma.fixture").WithOptions() // WARN: on gamma.fixture, because
	return client.Save(ctx, "x")
}
func startBeta(ctx context.Context, svc *beta.Service) error {
	client := alphaapi.NewClient(svc).ForHost(hostOf(ctx)) // WARN: on any hostname, because
	_, err := client.Load(ctx, "x")
	return err
}
func hostOf(ctx context.Context) string { return "delta.fixture" }
`},
			grants: []string{
				"alpha.fixture: PUB beta.fixture@gamma.fixture POST :444/save",
				"beta.fixture: PUB alpha.fixture@* GET :444/load",
			},
		},
		{
			name: "a client for another host",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	_ = betaapi.NewClient(svc).ForHost("gamma.fixture").Save(ctx, "x")
	return betaapi.NewClient(svc).ForHost(hostOf(ctx)).Save(ctx, "x")
}
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
func hostOf(ctx context.Context) string { return "delta.fixture" }
`},
			grants: []string{
				"alpha.fixture: PUB beta.fixture@gamma.fixture POST :444/save",
				"alpha.fixture: PUB beta.fixture@* POST :444/save",
			},
		},
		{
			name: "a method of the client that is written by hand",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error {
	_ = alphaapi.NewClient(svc).ForHost("gamma.fixture").LoadTwice(ctx, "x")
	return alphaapi.NewClient(svc).LoadTwice(ctx, "x")
}
`},
			grants: []string{
				"beta.fixture: PUB alpha.fixture GET :444/load",
				"beta.fixture: PUB alpha.fixture@gamma.fixture GET :444/load",
			},
		},
		{
			name: "a chain on the client in a method written by hand",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error { return alphaapi.NewClient(svc).LoadElsewhere(ctx, "x") }
`},
			grants: []string{
				"beta.fixture: PUB alpha.fixture GET :444/load",
				"beta.fixture: PUB alpha.fixture@gamma.fixture GET :444/load",
			},
		},
		{
			name: "a method written by hand that returns a client",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error {
	_, err := alphaapi.NewClient(svc).Elsewhere().Load(ctx, "x") // WARN: granting every endpoint of
	return err
}
`},
			grants: []string{"beta.fixture: PUB alpha.fixture@* GET :444/load"},
		},
		{
			name: "the trust root port of the client in a method written by hand",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error { return alphaapi.NewClient(svc).MintTwice(ctx) }
`},
			grants: []string{"beta.fixture: PUB alpha.fixture ANY :666/mint"},
		},
		{
			name: "executors",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	_, _, _, err := banksupportapi.NewExecutor(svc).RunSupport(ctx, "q") // WARN: the Executor is for tests
	return err
}
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
func unused(ctx context.Context, svc *beta.Service) error {
	_, _, _, err := banksupportapi.NewExecutor(svc).RunSupport(ctx, "q")
	return err
}
`},
		},
		{
			name: "code of a microservice that keeps another that it is given",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error {
	return helpers.NewStore(svc).Save(ctx)
}
`},
		},
		{
			name: "a microservice whose hostname is set",
			files: map[string]string{"main.go": `package main

import (
	"FIX/alpha"
	"github.com/microbus-io/fabric/application"
)

func main() {
	a := alpha.NewService()
	_ = a.SetHostname("gamma.fixture") // WARN: one whose hostname this sets gets none
	application.New().Add(a)
}
`},
		},
		{
			name: "a function of an *api package that takes a microservice",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error { return alphaapi.Warm(ctx, svc) }
`},
			grants: []string{"beta.fixture: PUB alpha.fixture GET :444/load"},
		},
		{
			name: "requests with grants",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.Fetch(ctx, svc, "https://beta.fixture:444/items/1") }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
func Fetch(ctx context.Context, svc service.Publisher, u string) error {
	_, _ = svc.Request(ctx, pub.GET(u), pub.GrantURL("GET beta.fixture:444/items/{id}", "ANY https://*:0/{path...}"))
	_, _ = svc.Request(ctx, pub.POST(u), pub.Grant(betaapi.Save))
	opts := []pub.Option{pub.Method("PUT"), pub.URL(u), pub.GrantURL(alphaapi.Load.MethodURL())}
	opts = append(opts, pub.Timeout(time.Second))
	_, _ = svc.Request(ctx, opts...)
	_, err := svc.Request(ctx, append(opts, pub.GrantURL("GET https://beta.fixture:444/more"))...)
	return err
}
`,
			},
			grants: []string{
				"alpha.fixture: PUB beta.fixture GET :444/items/{id}",
				"alpha.fixture: PUB * ANY :0/{path...}",
				"alpha.fixture: PUB beta.fixture POST :444/save",
				"alpha.fixture: PUB alpha.fixture GET :444/load",
				"alpha.fixture: PUB beta.fixture GET :444/more",
			},
		},
		{
			name: "requests whose grants may not apply",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.Fetch(ctx, svc, "https://beta.fixture:444/items/1", true) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
func Fetch(ctx context.Context, svc service.Publisher, u string, granted bool) error {
	opts := []pub.Option{pub.GET(u)}
	if granted {
		opts = append(opts, pub.GrantURL("GET beta.fixture:444/items/{id}"))
	}
	_, _ = svc.Request(ctx, opts...) // WARN: may not apply to every request that it makes
	others := []pub.Option{pub.GET(u), pub.GrantURL("GET beta.fixture:444/items/{id}")}
	if !granted {
		others = []pub.Option{pub.GET(u)}
	}
	_, _ = svc.Request(ctx, others...) // WARN: the options of the Request are out of sight
	made := []pub.Option{pub.GET(u), pub.GrantURL("GET beta.fixture:444/items/{id}")}
	if !granted {
		made = make([]pub.Option, 0)
	}
	_, _ = svc.Request(ctx, made...) // WARN: the options of the Request are out of sight
	returned := []pub.Option{pub.GET(u), pub.GrantURL("GET beta.fixture:444/items/{id}")}
	if !granted {
		returned, _ = options(u)
	}
	_, _ = svc.Request(ctx, returned...) // WARN: the options of the Request are out of sight
	copied := []pub.Option{pub.GET(u), pub.GrantURL("GET beta.fixture:444/items/{id}")}
	copy(copied, []pub.Option{pub.GET(u), pub.Noop()})
	_, _ = svc.Request(ctx, copied...) // WARN: the options of the Request are out of sight
	_, err := svc.Request(ctx, pub.GET(u), pub.GrantURL("GET beta.fixture:444/items/{id}?q=1")) // WARN: always fails
	return err
}

func options(u string) ([]pub.Option, error) { return []pub.Option{pub.GET(u)}, nil }
`,
			},
			grants: []string{"alpha.fixture: PUB * ANY *"},
		},
		{
			name: "options that other code can change",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.Fetch(ctx, svc) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
func Fetch(ctx context.Context, svc service.Publisher) error {
	viewed := []pub.Option{pub.GET("https://beta.fixture:444/a"), pub.Noop()}
	copy(viewed[1:], others())
	_, _ = svc.Request(ctx, viewed...) // WARN: the options of the Request are out of sight
	written := []pub.Option{pub.GET("https://beta.fixture:444/b")}
	written[0] = others()[0]
	_, _ = svc.Request(ctx, written...) // WARN: the options of the Request are out of sight
	given := []pub.Option{pub.GET("https://beta.fixture:444/c")}
	change(given)
	_, _ = svc.Request(ctx, given...) // WARN: the options of the Request are out of sight
	aliased := []pub.Option{pub.GET("https://beta.fixture:444/d")}
	alias := aliased
	alias[0] = others()[0]
	_, _ = svc.Request(ctx, aliased...) // WARN: the options of the Request are out of sight
	source := []pub.Option{pub.GET("https://beta.fixture:444/e")}
	derived := append(source, pub.Timeout(time.Second))
	_, _ = svc.Request(ctx, source...)  // WARN: the options of the Request are out of sight
	_, _ = svc.Request(ctx, derived...) // WARN: the options of the Request are out of sight
	granted := []pub.Option{pub.GET(target()), pub.GrantURL("GET beta.fixture:444/g")}
	granted[1] = pub.Noop()
	inherited := append(granted, pub.Timeout(time.Second))
	_, _ = svc.Request(ctx, inherited...) // WARN: the options of the Request are out of sight
	read := []pub.Option{pub.GET("https://beta.fixture:444/f")}
	_ = len(read)
	_, _ = svc.Request(ctx, read...) // WARN: the options of the Request are out of sight
	kept := []pub.Option{pub.GET("https://beta.fixture:444/g")}
	kept = append(kept, pub.Timeout(time.Second))
	_, err := svc.Request(ctx, append([]pub.Option{pub.Noop()}, kept...)...)
	return err
}

func others() []pub.Option { return []pub.Option{pub.Noop()} }

func target() string { return "https://beta.fixture:444/g" }

func change(opts []pub.Option) {}
`,
			},
			grants: []string{
				"alpha.fixture: PUB * ANY *",
				"alpha.fixture: PUB beta.fixture GET :444/g",
			},
		},
		{
			name: "requests without grants",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.Fetch(ctx, svc, "https://beta.fixture:444/items/1") }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
func Fetch(ctx context.Context, svc service.Publisher, u string) error {
	_, _ = svc.Request(ctx, pub.GET("https://beta.fixture:444/items/1"))
	_, err := svc.Request(ctx, pub.GET(u)) // WARN: granting a request to any URL
	return err
}
`,
			},
			grants: []string{
				"alpha.fixture: PUB beta.fixture GET :444/items/1",
				"alpha.fixture: PUB * GET *",
			},
		},
		{
			name: "a request through an interface of the project",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.Get(ctx, svc) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
type Bus interface {
	service.Publisher
}

func Get(ctx context.Context, bus Bus) error {
	_, err := bus.Request(ctx, pub.GET("https://beta.fixture:444/save"))
	return err
}
`,
			},
			grants: []string{"alpha.fixture: PUB beta.fixture GET :444/save"},
		},
		{
			name: "a request method used as a value",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	request := svc.Request // WARN: it is used as a value
	_, err := request(ctx)
	return err
}
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`},
		},
		{
			name: "hooks",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error { return shared.Listen(svc) }
`,
				"shared/shared.go": sharedGo + `
var Other service.Subscriber

func Listen(svc service.Subscriber) error {
	handler := func(ctx context.Context, n int) error { return nil }
	_, _ = alphaapi.NewHook(Other).OnTick(handler) // WARN: this hook may be refused
	_, err := alphaapi.NewHook(svc).OnTick(handler)
	return err
}
`,
			},
			grants: []string{"beta.fixture: HOOK alpha.fixture POST :417/on-tick"},
		},
		{
			name: "subscriptions",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error { return shared.Serve(svc, "//elsewhere.fixture/y") }
`,
				"shared/shared.go": sharedGo + `
func Serve(svc service.Subscriber, route string) error {
	handler := func(w http.ResponseWriter, r *http.Request) error { return nil }
	_ = svc.Subscribe("X", handler, sub.At("GET", "//other.fixture/x"))
	return svc.Subscribe("Y", handler, sub.At("GET", route)) // WARN: granting nothing for this subscription
}
`,
			},
			grants: []string{"beta.fixture: SUBSCRIBE  GET //other.fixture/x"},
		},
		{
			name: "a shared function that nothing calls",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
var _ = shared.Unused
`,
				"shared/shared.go": sharedGo + `
var Unused = 1

func Save(ctx context.Context, svc service.Publisher) error { return betaapi.NewClient(svc).Save(ctx, "x") }
`,
			},
		},
		{
			name: "a method that can be called through an interface",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	var s shared.Saver = shared.BetaSaver{}
	return s.Save(ctx, svc)
}
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
type Saver interface {
	Save(ctx context.Context, svc service.Publisher) error
}

type BetaSaver struct{}

func (BetaSaver) Save(ctx context.Context, svc service.Publisher) error { // WARN: it can be called through Saver
	return betaapi.NewClient(svc).Save(ctx, "x")
}

var _ Saver = BetaSaver{}
`,
			},
		},
		{
			name: "a method that can be called through an interface by way of a type that embeds its own",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.RunAll(ctx, svc, shared.Outer{}) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
type Job interface {
	Exec(ctx context.Context, svc service.Publisher) error
	Name() string
}

type Base struct{}

func (Base) Exec(ctx context.Context, svc service.Publisher) error { // WARN: it can be called through Job
	return betaapi.NewClient(svc).Save(ctx, "x")
}

type Middle struct{ *Base }

type Outer struct{ Middle }

func (Outer) Name() string { return "outer" }

// Lone is embedded by a type that no interface matches
type Lone struct{}

func (Lone) Exec(ctx context.Context, svc service.Publisher) error { return betaapi.NewClient(svc).Save(ctx, "y") }

type Unnamed struct{ Lone }

func RunAll(ctx context.Context, svc service.Publisher, jobs ...Job) error {
	for _, job := range jobs {
		err := job.Exec(ctx, svc)
		if err != nil {
			return err
		}
	}
	return Unnamed{}.Exec(ctx, svc)
}
`,
			},
			grants: []string{"alpha.fixture: PUB beta.fixture POST :444/save"},
		},
		{
			name: "options that a variable already holds",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	_, _ = shared.Results(ctx, svc)
	return shared.Opts(nil).Do(ctx, svc)
}
func startBeta(ctx context.Context, svc *beta.Service) error { return shared.Switch(ctx, svc, nil) }
`,
				"shared/shared.go": sharedGo + `
type Opts []pub.Option

func (o Opts) Do(ctx context.Context, svc service.Publisher) error {
	o = append(o, pub.GET("https://beta.fixture:444/a"))
	_, err := svc.Request(ctx, o...) // WARN: granting
	return err
}

func Switch(ctx context.Context, svc service.Publisher, x any) error {
	switch o := x.(type) {
	case []pub.Option:
		o = append(o, pub.GET("https://beta.fixture:444/b"))
		_, err := svc.Request(ctx, o...) // WARN: granting
		return err
	}
	_, err := svc.Request(ctx, named()...) // WARN: granting
	return err
}

func named() (opts []pub.Option) {
	opts = append(opts, pub.GET("https://beta.fixture:444/c"))
	return opts
}

func Results(ctx context.Context, svc service.Publisher) (opts []pub.Option, err error) {
	opts = append(opts, pub.GET("https://beta.fixture:444/d"))
	_, err = svc.Request(ctx, opts...)
	return nil, err
}
`,
			},
			grants: []string{
				"alpha.fixture: PUB * ANY *",
				"alpha.fixture: PUB beta.fixture GET :444/d",
				"beta.fixture: PUB * ANY *",
			},
		},
		{
			name: "a method with the name of a method of an interface but another signature",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.BetaSaver{}.Save(ctx, svc) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
type Saver interface {
	Save(ctx context.Context) error
}

type BetaSaver struct{}

func (BetaSaver) Save(ctx context.Context, svc service.Publisher) error {
	return betaapi.NewClient(svc).Save(ctx, "x")
}
`,
			},
			grants: []string{"alpha.fixture: PUB beta.fixture POST :444/save"},
		},
		{
			name: "a constructor of clients used as a value",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	newClient := betaapi.NewClient // WARN: it is used as a value
	return newClient(svc).Save(ctx, "x")
}
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`},
		},
		{
			name: "a trigger that is kept",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error {
	client := alphaapi.NewMulticastTrigger(svc) // WARN: granting every event of
	_ = client
	return nil
}
`},
			grants: []string{"beta.fixture: PUB alpha.fixture POST :417/on-tick"},
		},
		{
			name: "a request through an interface of a package that does not import Microbus",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return plain.Ping(ctx, svc) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"plain/plain.go": `package plain

import (
	"context"
	"net/http"
)

type Getter interface {
	GET(ctx context.Context, url string) (*http.Response, error)
}

func Ping(ctx context.Context, g Getter) error {
	_, err := g.GET(ctx, "https://beta.fixture:444/ping")
	return err
}
`,
			},
			grants: []string{"alpha.fixture: PUB beta.fixture GET :444/ping"},
		},
		{
			name: "a method expression",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	var s shared.Saver
	return (*shared.Saver).Save(&s, ctx, svc)
}
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
type Saver struct{}

func (*Saver) Save(ctx context.Context, svc service.Publisher) error { return betaapi.NewClient(svc).Save(ctx, "x") }
`,
			},
			grants: []string{"alpha.fixture: PUB beta.fixture POST :444/save"},
		},
		{
			name: "a method that can be called through an interface that the code writes out",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.RunAll(ctx, svc, shared.Job{}) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
type Job struct{}

func (Job) Exec(ctx context.Context, svc service.Publisher) error { // WARN: it can be called through
	return betaapi.NewClient(svc).Save(ctx, "x")
}

func RunAll(ctx context.Context, svc service.Publisher, jobs ...interface {
	Exec(ctx context.Context, svc service.Publisher) error
}) error {
	for _, j := range jobs {
		_ = j.Exec(ctx, svc)
	}
	return nil
}
`,
			},
		},
		{
			name: "code in the directory of a microservice that another gives itself to",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error { return helpers.Save(ctx, svc) }
`},
			grants: []string{"beta.fixture: PUB beta.fixture POST :444/save"},
		},
		{
			name: "functions that the application does not run",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
var _ = unused.Marker
`,
				"unused/unused.go": `package unused

import (
	"context"

	"FIX/alpha/alphaapi"
	"FIX/beta"
	"FIX/beta/betaapi"
	"github.com/microbus-io/fabric/service"
)

var Marker = 1

var Global service.Publisher

func Mint(ctx context.Context, svc *beta.Service) error {
	_, err := alphaapi.NewClient(svc).Mint(ctx, nil)
	return err
}

func Save(ctx context.Context) error { return betaapi.NewClient(Global).Save(ctx, "x") }
`,
			},
		},
		{
			name: "a method written by hand of a client that is kept",
			files: map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error {
	client := alphaapi.NewClient(svc) // WARN: granting every endpoint of
	return client.LoadTwice(ctx, "x") // WARN: may be refused
}
`},
			grants: []string{"beta.fixture: PUB alpha.fixture GET :444/load"},
		},
		{
			name: "a function with a type parameter",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.Save(ctx, svc) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
func Save[S service.Publisher](ctx context.Context, svc S) error { return betaapi.NewClient(svc).Save(ctx, "x") }
`,
			},
			grants: []string{"alpha.fixture: PUB beta.fixture POST :444/save"},
		},
		{
			name: "a closure of what a function is given",
			files: map[string]string{
				"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return shared.Later(svc)(ctx) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
				"shared/shared.go": sharedGo + `
func Later(svc service.Publisher) func(ctx context.Context) error {
	return func(ctx context.Context) error { return betaapi.NewClient(svc).Save(ctx, "x") }
}

var Handlers = []func(ctx context.Context, svc service.Publisher) error{
	func(ctx context.Context, svc service.Publisher) error { return betaapi.NewClient(svc).Save(ctx, "x") }, // WARN
}
`,
			},
			grants: []string{"alpha.fixture: PUB beta.fixture POST :444/save"},
		},
		{
			name: "imports under other names",
			files: map[string]string{"main.go": `package main

import (
	"context"

	app "github.com/microbus-io/fabric/application"
	a "FIX/alpha"
	. "FIX/beta/betaapi"
	b "FIX/beta"
	svcs "github.com/microbus-io/fabric/service"
)

func main() {
	x := a.NewService()
	x.SetOnStartup(func(ctx context.Context) error { return save(ctx, x) })
	app.New().Add(x, b.NewService())
}

func save(ctx context.Context, svc svcs.Publisher) error { return NewClient(svc).Save(ctx, "x") }
`},
			grants: []string{"alpha.fixture: PUB beta.fixture POST :444/save"},
		},
		{
			name: "a microservice made with connector.New",
			files: map[string]string{"main.go": `package main

import (
	"FIX/alpha"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
)

func main() {
	app := application.New()
	app.Add(alpha.NewService(), connector.New("gamma.fixture")) // WARN: no credentials for this microservice
}
`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)
			app, dir, written := resolveCase(t, tc.files)

			var grants []string
			for _, s := range app.Services {
				for _, c := range s.Calls {
					if strings.HasSuffix(strings.Split(c.Pos, ":")[0], "/intermediate.go") {
						continue
					}
					host := c.Host
					if c.ForHost != "" {
						host += "@" + c.ForHost
					}
					grants = append(grants, fmt.Sprintf("%s: %s %s %s %s", s.Hostname, c.Kind, host, c.Method, c.Route))
				}
			}
			slices.Sort(grants)
			grants = slices.Compact(grants)
			want := slices.Clone(tc.grants)
			slices.Sort(want)
			assert.Equal(want, grants)

			// The warnings of the lines marked WARN, and of no others
			rel := filepath.ToSlash(dir) + "/"
			var got []string
			for _, w := range app.Warnings {
				if strings.Contains(w, rel) {
					got = append(got, w)
				}
			}
			for name, content := range written {
				for i, line := range strings.Split(content, "\n") {
					_, marker, ok := strings.Cut(line, "// WARN")
					if !ok {
						continue
					}
					pos := fmt.Sprintf("%s%s:%d: ", rel, name, i+1)
					idx := slices.IndexFunc(got, func(w string) bool {
						return strings.HasPrefix(w, pos) && strings.Contains(w, strings.TrimSpace(strings.TrimPrefix(marker, ":")))
					})
					if assert.True(idx >= 0, "no warning at %s%s, among %v", pos, marker, got) {
						got = slices.Delete(got, idx, idx+1)
					}
				}
			}
			assert.Len(got, 0, "warnings of lines that are not marked: %v", got)
		})
	}
}

// sharedGo is the start of a shared package of a case.
const sharedGo = `package shared

import (
	"context"
	"net/http"
	"time"

	"FIX/alpha/alphaapi"
	"FIX/beta/betaapi"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/service"
	"github.com/microbus-io/fabric/sub"
)

var (
	_ context.Context
	_ time.Duration
	_ http.Handler
	_ alphaapi.Client
	_ betaapi.Client
	_ pub.Option
	_ service.Publisher
	_ sub.Option
)
`

// resolveCase writes the files of a case in a directory of its own beside the fixtures, and resolves its application.
// It returns the directory relative to the module, and the files as written.
func resolveCase(t *testing.T, files map[string]string) (app *App, rel string, written map[string]string) {
	t.Helper()
	dir, err := os.MkdirTemp("testdata", "case-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	casePath := testdataPath + "/" + filepath.Base(dir)
	written = map[string]string{}
	for name, content := range files {
		content = strings.ReplaceAll(content, `"FIX/`, `"`+testdataPath+"/")
		content = strings.ReplaceAll(content, `"CASE/`, `"`+casePath+"/")
		path := filepath.Join(dir, name)
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		if err != nil {
			t.Fatal(err)
		}
		written[name] = fixImports(content, casePath)
		err = os.WriteFile(path, []byte(written[name]), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}
	app, err = Resolve(filepath.Join(dir, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	return app, "cmd/internal/bundle/" + filepath.ToSlash(dir), written
}

// fixImports adds to the imports of a main.go of mainGo those that its functions use.
func fixImports(content string, casePath string) string {
	if !strings.HasPrefix(content, "package main\n\nimport (\n\t\"context\"\n\n\t\""+testdataPath+"/alpha\"\n\t\""+testdataPath+"/beta\"\n") {
		return content
	}
	var extra []string
	for _, imp := range []struct{ use, path string }{
		{"shared.", casePath + "/shared"},
		{"alphaapi.", testdataPath + "/alpha/alphaapi"},
		{"betaapi.", testdataPath + "/beta/betaapi"},
		{"service.", "github.com/microbus-io/fabric/service"},
		{"plain.", casePath + "/plain"},
		{"unused.", casePath + "/unused"},
		{"helpers.", testdataPath + "/alpha/helpers"},
		{"banksupportapi.", "github.com/microbus-io/fabric/exampleservices/banksupport/banksupportapi"},
	} {
		if strings.Contains(content, imp.use) {
			extra = append(extra, "\t\""+imp.path+"\"\n")
		}
	}
	return strings.Replace(content, "\t\""+testdataPath+"/beta\"\n", "\t\""+testdataPath+"/beta\"\n"+strings.Join(extra, ""), 1)
}

func TestResolve_IgnoredFile(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	app, dir, _ := resolveCase(t, map[string]string{
		"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`,
		"other.go": `//go:build neverset

package main

import "FIX/beta/betaapi"

var _ betaapi.Client
`,
		"tool.go": `//go:build ignore

package main

import "FIX/beta/betaapi"

var _ betaapi.Client
`,
		"fetch.go": `//go:build neverset

package main

import "context"

func fetch(ctx context.Context, svc *service) error {
	_, err := svc.GET(ctx, "https://beta.fixture:444/items")
	return err
}
`,
		"plain.go": `//go:build neverset

package main

import "net/http"

func plain(r *http.Request) string { return r.Header.Get("X") }
`,
	})
	assert.Contains(strings.Join(app.Warnings, "\n"), dir+"/other.go: the build leaves this file out")
	assert.NotContains(strings.Join(app.Warnings, "\n"), "tool.go")
	assert.Contains(strings.Join(app.Warnings, "\n"), dir+"/fetch.go: the build leaves this file out")
	assert.NotContains(strings.Join(app.Warnings, "\n"), "plain.go")
}

func TestResolve_Services(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// A microservice of the application is one whose NewService is used, whatever for
	app, _, _ := resolveCase(t, map[string]string{"main.go": `package main

import (
	"FIX/alpha"
	"FIX/beta"
	"github.com/microbus-io/fabric/application"
)

var makers = []func() *beta.Service{beta.NewService}

func main() {
	app := application.New()
	app.Add(alpha.NewService(), makers[0]())
}
`})
	var hosts []string
	for _, s := range app.Services {
		hosts = append(hosts, s.Hostname)
	}
	assert.Equal([]string{"alpha.fixture", "beta.fixture"}, hosts)

	// A factory that the application does not run does not add its microservice
	app, _, _ = resolveCase(t, map[string]string{"main.go": `package main

import (
	"FIX/alpha"
	"FIX/beta"
	"github.com/microbus-io/fabric/application"
)

func newBeta() *beta.Service { return beta.NewService() }

func main() {
	application.New().Add(alpha.NewService())
}
`})
	hosts = nil
	for _, s := range app.Services {
		hosts = append(hosts, s.Hostname)
	}
	assert.Equal([]string{"alpha.fixture"}, hosts)

	// An application with no microservice
	dir, err := os.MkdirTemp("testdata", "case-")
	if !assert.NoError(err) {
		return
	}
	defer os.RemoveAll(dir)
	err = os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644)
	if assert.NoError(err) {
		_, err = Resolve(filepath.Join(dir, "main.go"))
		assert.Contains(fmt.Sprint(err), "creates no microservices")
	}
}

func TestResolveService(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	app, err := ResolveService("testdata/alpha")
	if !assert.NoError(err) || !assert.Len(app.Services, 1) {
		return
	}
	s := app.Services[0]
	assert.Equal("alpha.fixture", s.Hostname)
	assert.Equal(testdataPath+"/alpha", s.Package)
	var routes []string
	for _, c := range s.Calls {
		routes = append(routes, c.Kind+" "+c.Route)
	}
	assert.Contains(routes, "SUBSCRIBE :444/load")
	assert.Contains(routes, "SUBSCRIBE :666/mint")
}

func TestResolve_UnusedFunctionOfMicroservice(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Alpha's helpers have functions whose calls would get a warning, and the application calls none of these
	app, _, _ := resolveCase(t, map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return helpers.Save(ctx, svc) }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`})
	assert.NotContains(strings.Join(app.Warnings, "\n"), "helpers.go:"+lineOfHelper(t, "betaapi.NewClient(Default)")+":")
	assert.NotContains(strings.Join(app.Warnings, "\n"), "helpers.go:"+lineOfHelper(t, "betaapi.NewClient(config.Bus)")+":")
}

// lineOfHelper returns the number of the line of the code in the helpers of alpha.
func lineOfHelper(t *testing.T, code string) string {
	file, err := os.ReadFile("testdata/alpha/helpers/helpers.go")
	if err != nil {
		t.Fatal(err)
	}
	before, _, ok := strings.Cut(string(file), code)
	if !ok {
		t.Fatalf("no '%s' in the helpers", code)
	}
	return strconv.Itoa(strings.Count(before, "\n") + 1)
}

func TestResolve_CodeOfMicroserviceGivenAnother(t *testing.T) {
	t.Parallel()

	// A call in the code of alpha whose microservice the code does not show is not taken for a call of alpha
	for name, tc := range map[string]struct {
		call string
		line string // the code of the call in helpers.go
	}{
		"field of an argument":     {`return helpers.Run(ctx, helpers.Config{Bus: svc})`, `betaapi.NewClient(config.Bus)`},
		"field of a receiver":      {`return helpers.Saver{Bus: svc}.Do(ctx)`, `betaapi.NewClient(s.Bus)`},
		"field that code keeps":    {`return helpers.NewStore(svc).Save(ctx)`, `betaapi.NewClient(s.svc)`},
		"package variable":         {`helpers.Default = svc; return helpers.SaveDefault(ctx)`, `betaapi.NewClient(Default)`},
		"function literal, on 666": {`return helpers.Mint(ctx, svc)`, `pub.POST("https://beta.fixture:666/mint")`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)
			app, _, _ := resolveCase(t, map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error { ` + tc.call + ` }
`})
			pos := "alpha/helpers/helpers.go:" + lineOfHelper(t, tc.line)
			assert.Contains(strings.Join(app.Warnings, "\n"), pos+": this call may be refused, because the code does not show the microservice that makes it")
			for _, s := range app.Services {
				for _, c := range s.Calls {
					assert.False(strings.HasSuffix(c.Pos, pos), "%s: %v", s.Hostname, c)
				}
			}
		})
	}
}

func TestResolve_ClientKeptInMethodOfClient(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// A method of the client that keeps a client in a variable gets a warning where it is called, and not otherwise
	files := func(call string) map[string]string {
		return map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return nil }
func startBeta(ctx context.Context, svc *beta.Service) error { return alphaapi.NewClient(svc).` + call + `(ctx, "x") }
`}
	}
	app, _, _ := resolveCase(t, files("LoadKept"))
	assert.Contains(strings.Join(app.Warnings, "\n"), "alpha/alphaapi/clientext.go:61: this call of Load may be refused")
	app, _, _ = resolveCase(t, files("LoadTwice"))
	assert.NotContains(strings.Join(app.Warnings, "\n"), "this call of Load may be refused")
}

func TestResolve_ReceiverOfMethodOfClient(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	call := func(expr string) string {
		app, _, _ := resolveCase(t, map[string]string{"main.go": mainGo + `
func startAlpha(ctx context.Context, svc *alpha.Service) error { return alphaapi.NewClient(svc).` + expr + ` }
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
`})
		return strings.Join(app.Warnings, "\n")
	}
	// The trust root port of another microservice, through the microservice of the client
	assert.Contains(call("Escalate(ctx)"), "granting alpha.fixture nothing for this call to the trust root port")
	// The client given to a function, and taken as a method value
	escaped := "the calls that this client makes may be refused, because it is used other than to call its methods"
	assert.Contains(call(`LoadMany(ctx, []string{"x"})`), "alphaapi/clientext.go:83: "+escaped)
	assert.Contains(call(`LoadLater(ctx, "x")`), "alphaapi/clientext.go:93: "+escaped)
	assert.NotContains(call(`LoadTwice(ctx, "x")`), escaped)
}

// TestResolve_Dependency is of a module outside of the main one that does not import Microbus, and makes requests through
// an interface of its own. It cannot run in parallel, since it sets the environment of go list.
func TestResolve_Dependency(t *testing.T) {
	assert := testarossa.For(t)

	// A go.mod of the framework with one more module
	dir := t.TempDir()
	for name, content := range map[string]string{
		"go.mod": "module example.com/dep\n\ngo 1.27\n",
		"dep.go": `package dep

import (
	"context"
	"net/http"
)

type Getter interface {
	GET(ctx context.Context, url string) (*http.Response, error)
}

type Config struct{ Bus Getter }

var (
	Bus   Getter
	ByKey = map[string]Getter{}
	Queue = make(chan Getter, 1)
	Other any
)

func Run(g Getter)                {}
func RunAll(all []Getter)         {}
func RunLater(f func() Getter)    {}
func Count(all []any, f func()) {}
`,
	} {
		err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644)
		if !assert.NoError(err) {
			return
		}
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		content, err := os.ReadFile(filepath.Join("..", "..", "..", name))
		if !assert.NoError(err) {
			return
		}
		if name == "go.mod" {
			content = append(content, "\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => "+dir+"\n"...)
		}
		err = os.WriteFile(filepath.Join(dir, "app"+filepath.Ext(name)), content, 0o644)
		if !assert.NoError(err) {
			return
		}
	}
	t.Setenv("GOFLAGS", "-modfile="+filepath.Join(dir, "app.mod"))

	const code = `
func startAlpha(ctx context.Context, svc *alpha.Service) error {
	dep.Run(svc)                                      // GIVEN
	dep.RunAll([]dep.Getter{svc})                     // GIVEN
	dep.RunLater(func() dep.Getter { return svc })    // GIVEN
	_ = dep.Config{Bus: svc}                          // HELD
	dep.Bus = svc                                     // HELD
	dep.ByKey["a"] = svc                              // HELD
	dep.ByKey = map[string]dep.Getter{"a": svc}       // HELD
	dep.Queue <- svc                                  // HELD
	dep.Bus, _ = pair(svc)                            // HELD
	dep.Other = svc
	dep.Count([]any{svc}, func() {})
	return nil
}
func startBeta(ctx context.Context, svc *beta.Service) error { return nil }
func pair(svc *alpha.Service) (*alpha.Service, error) { return svc, nil }
`
	app, rel, written := resolveCase(t, map[string]string{
		"main.go": strings.Replace(mainGo, "\t\"context\"\n\n", "\t\"context\"\n\n\t\"example.com/dep\"\n", 1) + code,
	})
	warnings := strings.Join(app.Warnings, "\n") + "\n"
	for i, line := range strings.Split(written["main.go"], "\n") {
		pos := fmt.Sprintf("%s/main.go:%d: ", rel, i+1)
		switch {
		case strings.HasSuffix(line, "// GIVEN"):
			assert.Contains(warnings, pos+"the requests that dep.", line)
		case strings.HasSuffix(line, "// HELD"):
			assert.Contains(warnings, pos+"the requests that dep.", line)
			assert.Contains(warnings, "makes with the microservice that it holds get no grant")
		default:
			assert.NotContains(warnings, pos, line)
		}
	}
}
