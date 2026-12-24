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
Package define is the vocabulary for a microservice's api package definition.go, where every feature the
microservice exposes is declared as a define.* var: Function, Web, Task, Workflow, OutboundEvent,
InboundEvent, Config, Metric, and Ticker. cmd/genservice generates the rest of the microservice from
these declarations.

Write only statically resolvable values: literals, the In/Out/Value type carriers (e.g. In: FooIn{},
Value: int(0)), and references to other define.* vars (e.g. an InboundEvent's Source). A duration is a
string that time.ParseDuration accepts, e.g. TimeBudget: "5s". Every declaration sets Name to the name of
its var, e.g. var Foo = define.Function{Name: "Foo", ...}, so that code can name the feature at run time,
e.g. svc.ActivateSubscription(fooapi.Foo.Name).
*/
package define

import (
	"strings"
)

// LoadBalancing values for an endpoint's queue behavior. The empty string (the default) uses a
// queue named after the hostname, load-balancing requests among all peers.
const (
	Default = "default" // explicit form of the hostname-named queue: load-balanced among all peers
	None    = "none"    // no queue: multicast to all peers
)

// Metric kinds.
const (
	Counter   = "counter"
	Gauge     = "gauge"
	Histogram = "histogram"
)

// Function is a unicast or multicast request-response RPC endpoint.
type Function struct {
	Name           string   // the name of the var that declares the feature, e.g. "MyFeature"
	Host           string   // the api package's Hostname const
	Method         string   // GET, POST, ..., or ANY
	Route          string   // e.g. ":443/my-func" or "//host/path"
	RequiredClaims string   // boolean expression over JWT claims; empty means open
	TimeBudget     string   // per-endpoint max duration, e.g. "5s"; empty keeps the caller's budget
	LoadBalancing  string   // "" (default), define.None, or a custom queue name
	Manual         bool     // registered via sub.Manual(); brought online later with svc.ActivateSubscription
	Tags           []string // sub.Tag labels for grouping subscriptions (e.g. "python")
	In             any      // the FooIn{} struct, as a type carrier
	Out            any      // the FooOut{} struct, as a type carrier
}

// URL is the full URL of the endpoint, joined with its Host.
func (f Function) URL() string { return joinHostAndPath(f.Host, f.Route) }

// MethodURL is the method of the endpoint followed by its full URL, e.g. "GET https://my.service/path". The method is
// the one that the endpoint is declared with, ANY included.
func (f Function) MethodURL() string { return joinMethodAndURL(f.Method, f.URL()) }

// Web is a raw http.ResponseWriter / *http.Request handler endpoint. It carries no In/Out.
type Web struct {
	Name           string   // the name of the var that declares the feature, e.g. "MyFeature"
	Host           string   // the api package's Hostname const
	Method         string   // GET, POST, ..., or ANY
	Route          string   // e.g. ":443/my-func" or "//host/path"
	RequiredClaims string   // boolean expression over JWT claims; empty means open
	TimeBudget     string   // per-endpoint max duration, e.g. "5s"; empty keeps the caller's budget
	LoadBalancing  string   // "" (default), define.None, or a custom queue name
	Manual         bool     // registered via sub.Manual(); brought online later with svc.ActivateSubscription
	Tags           []string // sub.Tag labels for grouping subscriptions (e.g. "python")
}

// URL is the full URL of the endpoint, joined with its Host.
func (w Web) URL() string { return joinHostAndPath(w.Host, w.Route) }

// MethodURL is the method of the endpoint followed by its full URL, e.g. "GET https://my.service/path". The method is
// the one that the endpoint is declared with, ANY included.
func (w Web) MethodURL() string { return joinMethodAndURL(w.Method, w.URL()) }

// Task is a workflow task endpoint, invoked with a *workflow.Flow carrier.
type Task struct {
	Name           string   // the name of the var that declares the feature, e.g. "MyFeature"
	Host           string   // the api package's Hostname const
	Method         string   // GET, POST, ..., or ANY
	Route          string   // e.g. ":443/my-func" or "//host/path"
	RequiredClaims string   // boolean expression over JWT claims; empty means open
	TimeBudget     string   // per-endpoint max duration, e.g. "5s"; empty keeps the caller's budget
	LoadBalancing  string   // "" (default), define.None, or a custom queue name
	Manual         bool     // registered via sub.Manual(); brought online later with svc.ActivateSubscription
	Tags           []string // sub.Tag labels for grouping subscriptions (e.g. "python")
	In             any      // the FooIn{} struct, as a type carrier
	Out            any      // the FooOut{} struct, as a type carrier
}

// URL is the full URL of the endpoint, joined with its Host.
func (t Task) URL() string { return joinHostAndPath(t.Host, t.Route) }

// MethodURL is the method of the endpoint followed by its full URL, e.g. "GET https://my.service/path". The method is
// the one that the endpoint is declared with, ANY included.
func (t Task) MethodURL() string { return joinMethodAndURL(t.Method, t.URL()) }

// Workflow is a workflow graph endpoint.
type Workflow struct {
	Name           string   // the name of the var that declares the feature, e.g. "MyFeature"
	Host           string   // the api package's Hostname const
	Method         string   // GET, POST, ..., or ANY
	Route          string   // e.g. ":443/my-func" or "//host/path"
	RequiredClaims string   // boolean expression over JWT claims; empty means open
	TimeBudget     string   // per-endpoint max duration, e.g. "5s"; empty keeps the caller's budget
	LoadBalancing  string   // "" (default), define.None, or a custom queue name
	Manual         bool     // registered via sub.Manual(); brought online later with svc.ActivateSubscription
	Tags           []string // sub.Tag labels for grouping subscriptions (e.g. "python")
	In             any      // the FooIn{} struct, as a type carrier
	Out            any      // the FooOut{} struct, as a type carrier
}

// URL is the full URL of the endpoint, joined with its Host.
func (g Workflow) URL() string { return joinHostAndPath(g.Host, g.Route) }

// MethodURL is the method of the endpoint followed by its full URL, e.g. "GET https://my.service/path". The method is
// the one that the endpoint is declared with, ANY included.
func (g Workflow) MethodURL() string { return joinMethodAndURL(g.Method, g.URL()) }

// OutboundEvent is an event this microservice fires for subscribers to consume. Each sink sets its own required
// claims, time budget and load balancing on its InboundEvent.
type OutboundEvent struct {
	Name   string // the name of the var that declares the feature, e.g. "MyFeature"
	Host   string // the api package's Hostname const
	Method string // GET, POST, ..., or ANY
	Route  string // e.g. ":417/on-my-event"
	In     any    // the FooIn{} struct, as a type carrier
	Out    any    // the FooOut{} struct, as a type carrier
}

// URL is the full URL of the endpoint, joined with its Host.
func (e OutboundEvent) URL() string { return joinHostAndPath(e.Host, e.Route) }

// MethodURL is the method of the endpoint followed by its full URL, e.g. "GET https://my.service/path". The method is
// the one that the endpoint is declared with, ANY included.
func (e OutboundEvent) MethodURL() string { return joinMethodAndURL(e.Method, e.URL()) }

// InboundEvent subscribes this microservice to an event fired by another. Source references the
// source microservice's OutboundEvent var, so a removed or renamed event is a compile error here.
// The InboundEvent var is named after the source event, and names the Service method that handles it.
type InboundEvent struct {
	Name           string        // the name of the var that declares the feature, e.g. "MyFeature"
	Source         OutboundEvent // the source microservice's OutboundEvent var
	RequiredClaims string        // boolean expression over JWT claims; empty means open
	TimeBudget     string        // per-endpoint max duration, e.g. "5s"; empty keeps the caller's budget
	LoadBalancing  string        // "" (default), define.None, or a custom queue name
	Manual         bool          // registered via sub.Manual(); brought online later with svc.ActivateSubscription
	Tags           []string      // sub.Tag labels for grouping subscriptions (e.g. "python")
}

// Config is a runtime configuration property, sourced as a string then converted to Value's Go type.
type Config struct {
	Name       string // the name of the var that declares the feature, e.g. "MyFeature"
	Value      any    // getter return type carrier: string(""), int(0), ..., time.Duration(0), or MyStruct{}
	Default    string // raw default string, as it would appear in YAML; empty means no default
	Validation string // cfg validation applied to the raw string, e.g. "int [1,]", "url", "json"
	Secret     bool   // never logged
	Callback   bool   // OnChanged<Name> fires when the value changes
}

// Metric is a counter, gauge, or histogram.
type Metric struct {
	Name       string    // the name of the var that declares the feature, e.g. "MyFeature"
	Kind       string    // define.Counter | define.Gauge | define.Histogram
	Value      any       // recorder value type carrier: a numeric conversion, e.g. int(0) or float64(0)
	Labels     []string  // label parameter names (string-typed)
	Buckets    []float64 // histogram bucket boundaries
	OTelName   string    // the OpenTelemetry metric name
	Observable bool      // measured just-in-time via the OnObserve<Name> callback
}

// Ticker runs a recurring operation on a schedule.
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
