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
Package define is the vocabulary of definition.go, the file in the api package of a microservice that declares each of the
microservice's features as a var: a [Function], [Web], [Task], [Workflow], [OutboundEvent], [InboundEvent], [Config],
[Metric] or [Ticker]. The godoc of the var is the description of the feature. cmd/genservice generates the client, the mock
and the rest of the boilerplate from these declarations.

For example:

	// Multiply returns the product of two numbers.
	var Multiply = define.Function{ // MARKER: Multiply
		Name: "Multiply",
		Host: Hostname, Method: "GET", Route: ":443/multiply",
		In:  MultiplyIn{},
		Out: MultiplyOut{},
	}

cmd/genservice reads the declarations without running the code, so it refuses a setting given as a variable, a constant of
your own or an expression. Write each one as a literal, or as a constant of this package, such as [None]. The exceptions
are Host, which is the Hostname constant of the api package, and the Source of an InboundEvent, which is a var of another
api package. In, Out and Value only convey a type, and their value is ignored: write a zero value, such as MultiplyIn{} or
int(0). A duration is a string that time.ParseDuration accepts, such as "5s", and must be positive.

Every declaration sets Name to the name of its var, so that code can name the feature at run time, such as in
svc.ActivateSubscription(myapi.Multiply.Name).
*/
package define

import (
	"strings"
)

// LoadBalancing values of an endpoint. An empty value is the same as [Default]. Any other value is the name of a custom
// queue: requests are load-balanced among the subscriptions with the same queue name.
const (
	Default = "default" // each request goes to one of the replicas of the microservice
	None    = "none"    // each request goes to all the replicas of the microservice
)

// Kinds of a [Metric].
const (
	Counter   = "counter"
	Gauge     = "gauge"
	Histogram = "histogram"
)

// Function is a functional endpoint (RPC), with typed arguments and results.
type Function struct {
	Name           string   // the name of the var that declares the feature, e.g. "MyFeature"
	Host           string   // the api package's Hostname const
	Method         string   // GET, POST, ..., or ANY
	Route          string   // e.g. ":443/my-feature" or "//host/path"
	RequiredClaims string   // boolean expression over JWT claims, e.g. "roles->'admin'"; empty admits every caller
	TimeBudget     string   // the most time for a request, e.g. "5s", unless the caller's budget is shorter; empty sets none
	LoadBalancing  string   // "" (default), define.None, or a custom queue name
	Manual         bool     // receives no requests until svc.ActivateSubscription is called
	Tags           []string // labels for grouping subscriptions, e.g. "python"
	In             any      // the arguments, as a zero value of their struct, e.g. MyFeatureIn{}
	Out            any      // the results, as a zero value of their struct, e.g. MyFeatureOut{}
}

// URL returns the full URL of the endpoint, e.g. "https://my.service/path". It is on the Host of the endpoint, unless the
// Route names a hostname of its own.
func (f Function) URL() string { return joinHostAndPath(f.Host, f.Route) }

// MethodURL returns the method of the endpoint followed by its full URL, e.g. "GET https://my.service/path". The method is
// the one that the endpoint is declared with, ANY included.
func (f Function) MethodURL() string { return joinMethodAndURL(f.Method, f.URL()) }

// Web is a web handler endpoint, which works with an http.ResponseWriter and an http.Request rather than with typed
// arguments and results.
type Web struct {
	Name           string   // the name of the var that declares the feature, e.g. "MyFeature"
	Host           string   // the api package's Hostname const
	Method         string   // GET, POST, ..., or ANY
	Route          string   // e.g. ":443/my-feature" or "//host/path"
	RequiredClaims string   // boolean expression over JWT claims, e.g. "roles->'admin'"; empty admits every caller
	TimeBudget     string   // the most time for a request, e.g. "5s", unless the caller's budget is shorter; empty sets none
	LoadBalancing  string   // "" (default), define.None, or a custom queue name
	Manual         bool     // receives no requests until svc.ActivateSubscription is called
	Tags           []string // labels for grouping subscriptions, e.g. "python"
}

// URL returns the full URL of the endpoint, e.g. "https://my.service/path". It is on the Host of the endpoint, unless the
// Route names a hostname of its own.
func (w Web) URL() string { return joinHostAndPath(w.Host, w.Route) }

// MethodURL returns the method of the endpoint followed by its full URL, e.g. "GET https://my.service/path". The method is
// the one that the endpoint is declared with, ANY included.
func (w Web) MethodURL() string { return joinMethodAndURL(w.Method, w.URL()) }

// Task is a task endpoint, a step of a workflow. Its In fields are read from the state of the flow, and its Out fields are
// written to it.
type Task struct {
	Name           string   // the name of the var that declares the feature, e.g. "MyFeature"
	Host           string   // the api package's Hostname const
	Method         string   // GET, POST, ..., or ANY
	Route          string   // e.g. ":428/my-feature"
	RequiredClaims string   // boolean expression over JWT claims, e.g. "roles->'admin'"; empty admits every caller
	TimeBudget     string   // the most time for a request, e.g. "5s", unless the caller's budget is shorter; empty sets none
	LoadBalancing  string   // "" (default), define.None, or a custom queue name
	Manual         bool     // receives no requests until svc.ActivateSubscription is called
	Tags           []string // labels for grouping subscriptions, e.g. "python"
	In             any      // the inputs, as a zero value of their struct, e.g. MyFeatureIn{}
	Out            any      // the outputs, as a zero value of their struct, e.g. MyFeatureOut{}
}

// URL returns the full URL of the endpoint, e.g. "https://my.service/path". It is on the Host of the endpoint, unless the
// Route names a hostname of its own.
func (t Task) URL() string { return joinHostAndPath(t.Host, t.Route) }

// MethodURL returns the method of the endpoint followed by its full URL, e.g. "GET https://my.service/path". The method is
// the one that the endpoint is declared with, ANY included.
func (t Task) MethodURL() string { return joinMethodAndURL(t.Method, t.URL()) }

// Workflow is an endpoint that returns the graph of a workflow. In and Out are the inputs and outputs of the workflow.
type Workflow struct {
	Name           string   // the name of the var that declares the feature, e.g. "MyFeature"
	Host           string   // the api package's Hostname const
	Method         string   // GET, POST, ..., or ANY
	Route          string   // e.g. ":428/my-feature"
	RequiredClaims string   // boolean expression over JWT claims, e.g. "roles->'admin'"; empty admits every caller
	TimeBudget     string   // the most time for a request, e.g. "5s", unless the caller's budget is shorter; empty sets none
	LoadBalancing  string   // "" (default), define.None, or a custom queue name
	Manual         bool     // receives no requests until svc.ActivateSubscription is called
	Tags           []string // labels for grouping subscriptions, e.g. "python"
	In             any      // the inputs, as a zero value of their struct, e.g. MyFeatureIn{}
	Out            any      // the outputs, as a zero value of their struct, e.g. MyFeatureOut{}
}

// URL returns the full URL of the endpoint, e.g. "https://my.service/path". It is on the Host of the endpoint, unless the
// Route names a hostname of its own.
func (g Workflow) URL() string { return joinHostAndPath(g.Host, g.Route) }

// MethodURL returns the method of the endpoint followed by its full URL, e.g. "GET https://my.service/path". The method is
// the one that the endpoint is declared with, ANY included.
func (g Workflow) MethodURL() string { return joinMethodAndURL(g.Method, g.URL()) }

// OutboundEvent is an event that this microservice fires for other microservices to consume. Each of them sets its own
// required claims, time budget and load balancing on its [InboundEvent].
type OutboundEvent struct {
	Name   string // the name of the var that declares the feature, e.g. "MyFeature"
	Host   string // the api package's Hostname const
	Method string // GET, POST, ..., or ANY
	Route  string // e.g. ":417/on-my-event"
	In     any    // the arguments, as a zero value of their struct, e.g. MyFeatureIn{}
	Out    any    // the results, as a zero value of their struct, e.g. MyFeatureOut{}
}

// URL returns the full URL of the endpoint, e.g. "https://my.service/path". It is on the Host of the endpoint, unless the
// Route names a hostname of its own.
func (e OutboundEvent) URL() string { return joinHostAndPath(e.Host, e.Route) }

// MethodURL returns the method of the endpoint followed by its full URL, e.g. "GET https://my.service/path". The method is
// the one that the endpoint is declared with, ANY included.
func (e OutboundEvent) MethodURL() string { return joinMethodAndURL(e.Method, e.URL()) }

// InboundEvent subscribes this microservice to an event that another microservice fires. Source refers to the
// [OutboundEvent] var of that microservice, so an event that is removed or renamed is a compile error here. Give the
// InboundEvent var the same name as the source event. The method of the Service that handles the event has that name too.
type InboundEvent struct {
	Name           string        // the name of the var that declares the feature, e.g. "MyFeature"
	Source         OutboundEvent // the source microservice's OutboundEvent var
	RequiredClaims string        // boolean expression over JWT claims, e.g. "roles->'admin'"; empty admits every caller
	TimeBudget     string        // the most time for a request, e.g. "5s", unless the caller's budget is shorter; empty sets none
	LoadBalancing  string        // "" (default), define.None, or a custom queue name
	Manual         bool          // receives no requests until svc.ActivateSubscription is called
	Tags           []string      // labels for grouping subscriptions, e.g. "python"
}

// Config is a configuration property. Its value is set as a string, which the generated getter converts to the type of
// Value.
type Config struct {
	Name       string // the name of the var that declares the feature, e.g. "MyFeature"
	Value      any    // type of the value: string(""), int(0), float64(0), bool(false), time.Duration(0), MyStruct{}, []int{}, etc.
	Default    string // default value as a string, e.g. "5s", or JSON for a composite; empty means no default
	Validation string // validation rule, e.g. "int [1,]", "url", "optional url", or "json" for a composite
	Secret     bool   // masked in the log
	Callback   bool   // calls OnChanged<Name> when the value changes
}

// Metric is a counter, gauge, or histogram. The generated code records it with Increment<Name> if it is a counter, or else
// with Record<Name>.
type Metric struct {
	Name       string    // the name of the var that declares the feature, e.g. "MyFeature"
	Kind       string    // define.Counter | define.Gauge | define.Histogram
	Value      any       // type of the recorded value: int(0), float64(0), or time.Duration(0), recorded in seconds
	Labels     []string  // names of the labels, which are string parameters of the recorder, e.g. "http_method"
	Buckets    []float64 // upper bounds of the buckets, required for a histogram, e.g. []float64{0.1, 1, 10}
	OTelName   string    // the OpenTelemetry name of the metric, e.g. "myapp_orders", without a _total suffix
	Observable bool      // calls OnObserve<Name> to record the metric just before metrics are collected
}

// Ticker is a recurring operation that runs at a set interval.
type Ticker struct {
	Name     string // the name of the var that declares the feature, e.g. "MyFeature"
	Interval string // duration between iterations, e.g. "30s"
}

// joinMethodAndURL joins the method of an endpoint, which is ANY if it is empty, and its URL.
func joinMethodAndURL(method string, url string) string {
	if method == "" {
		method = "ANY"
	}
	return strings.ToUpper(method) + " " + url
}

// joinHostAndPath mirrors httpx.JoinHostAndPath.
func joinHostAndPath(host string, route string) string {
	rest, everyHost := strings.CutPrefix(route, "//*")
	everyHost = everyHost && (rest == "" || rest[0] == ':' || rest[0] == '/')
	if everyHost {
		// //*:1080/path
		route = rest
	}
	if route == "" {
		// (empty)
		return "https://" + host
	}
	if strings.HasPrefix(route, ":") {
		// :1080/path
		if i := strings.LastIndex(host, ":"); i >= 0 && !strings.Contains(host[i:], "]") {
			host = host[:i]
		}
		return "https://" + host + route
	}
	if strings.HasPrefix(route, "//") && !everyHost {
		// //host.name/path/with/slash
		return "https:" + route
	}
	if strings.HasPrefix(route, "/") {
		// /path/with/slash
		return "https://" + host + route
	}
	if !strings.Contains(route, "://") {
		// path/with/no/slash
		return "https://" + host + "/" + route
	}
	return route
}
