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

package sub

import (
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/microbus-io/boolexp"
	"github.com/microbus-io/errors"
)

// Option is used to construct a subscription in Connector.Subscribe.
type Option func(sub *Subscription) error

// maxQueueLength is the length of the longest queue name.
const maxQueueLength = 1024

// Queue names the queue of the subscription, in letters, digits and dots, up to 1024 characters.
// Requests are load-balanced among all consumers with the same queue name.
// An empty name is an error. Use [NoQueue] for a subscription without a queue.
func Queue(queue string) Option {
	return func(sub *Subscription) error {
		if len(queue) > maxQueueLength {
			return errors.New("queue name too long at %d characters", len(queue))
		}
		match, err := regexp.MatchString(`^[a-zA-Z0-9\.]+$`, queue)
		if err != nil {
			return errors.Trace(err)
		}
		if !match {
			return errors.New("invalid queue name '%s'", queue)
		}
		sub.Queue = queue
		return nil
	}
}

// NoQueue sets no queue for this subscription.
// Requests are not load-balanced: all instances of this microservice receive each request.
func NoQueue() Option {
	return func(sub *Subscription) error {
		sub.Queue = ""
		return nil
	}
}

// DefaultQueueName is the Queue of a subscription whose queue is named after the hostname of the microservice. The connector
// replaces it with the hostname when it activates the subscription, since the hostname can change until then. It is not a
// name that [Queue] accepts.
const DefaultQueueName = "(default)"

// DefaultQueue names the queue of this subscription after the hostname of the microservice, which is the default.
// Requests are load-balanced among all instances of this microservice.
func DefaultQueue() Option {
	return func(sub *Subscription) error {
		sub.Queue = DefaultQueueName
		return nil
	}
}

/*
RequiredClaims requires that the claims of the actor associated with the request satisfy the boolean expression.
For example:

	(roles->'admin' || roles->'manager') && region=="US"

The =~ and !~ operators evaluate the left operand against a regexp.
String constants, including regexp patterns, must be quoted using single quotes, double quotes or backticks.
An expression that is empty or malformed is an error.

A request whose actor does not satisfy the expression is denied with a 403 forbidden error, and one that carries no
valid access token with a 401 unauthorized error.
*/
func RequiredClaims(boolExp string) Option {
	return func(sub *Subscription) error {
		expr, err := boolexp.Parse(boolExp)
		if err != nil {
			return errors.Trace(err)
		}
		sub.RequiredClaims = expr
		return nil
	}
}

// Description sets a human-readable description for the subscription. It appears in the OpenAPI document of the
// microservice if the endpoint does, which inbound events and endpoints on the private port 127 do not.
func Description(text string) Option {
	return func(sub *Subscription) error {
		sub.Description = text
		return nil
	}
}

// TimeBudget declares the most time that a request may take in the endpoint's handler. The budget of a request is the
// smaller of the caller's budget and this one, and the handler's context ends slightly before it runs out, to leave time
// for the reply to reach the caller. The handler has to return when its context ends, since it is not stopped otherwise.
// A request whose budget is too small to leave that time fails with a 504 without reaching the handler. A zero or
// negative duration declares no budget. The deadline binds only this handler's own context: it does not change how long
// an upstream caller waits.
func TimeBudget(d time.Duration) Option {
	return func(sub *Subscription) error {
		if d < 0 {
			d = 0
		}
		sub.TimeBudget = d
		return nil
	}
}

// Method overrides the default "ANY" method of a subscription. It accepts GET, HEAD, POST, PUT, DELETE, OPTIONS, TRACE,
// PATCH, or "ANY" to match any method. The method is case-insensitive and is normalized to uppercase. Any other method,
// including an empty one, is an error.
func Method(method string) Option {
	return func(sub *Subscription) error {
		upper := strings.ToUpper(method)
		if !knownMethods[upper] {
			return errors.New("unsupported HTTP method '%s'", method, http.StatusMethodNotAllowed)
		}
		sub.Method = upper
		return nil
	}
}

/*
Route overrides the default route of a subscription, which is its name in kebab-case, such as ":443/my-subscription".
The port of the default route is 443 for a [Function] or [Web], 417 for an [InboundEvent], and 428 for a [Task] or
[Workflow]. An empty route stands for the default route.

If the route does not include a hostname, it is resolved relative to the microservice's default hostname.
If the route does not specify a port, 443 is used, or 80 if the route starts with http://, whatever the type of the
subscription. Port 0 designates any port other than 127 and 666.
The hostname * designates every hostname, so that the subscription receives the requests to a port of any microservice.
Write such a route with a leading //*, since https://* is an error.
Path arguments are designated by curly braces.

Examples of valid routes:

	(empty)
	/
	/path
	:1080
	:1080/
	:1080/path
	:0/any/port
	/path/with/slash
	path/with/no/slash
	/section/{section}/page/{page...}
	https://www.example.com/path
	https://www.example.com:1080/path
	//www.example.com:1080/path
	//*:1080/path
*/
func Route(route string) Option {
	return func(sub *Subscription) error {
		sub.specPath = route
		return nil
	}
}

// At sets both the method and the route of a subscription in a single option.
// It is shorthand for [Method] followed by [Route], and accepts the same methods and routes.
func At(method string, route string) Option {
	return func(sub *Subscription) error {
		upper := strings.ToUpper(method)
		if !knownMethods[upper] {
			return errors.New("unsupported HTTP method '%s'", method, http.StatusMethodNotAllowed)
		}
		sub.Method = upper
		sub.specPath = route
		return nil
	}
}

// Function declares the subscription as a typed function (RPC) endpoint.
// The inputs and outputs values are zero-value struct instances used for OpenAPI schema reflection.
func Function(inputs any, outputs any) Option {
	return func(sub *Subscription) error {
		if sub.Type != "" {
			return errors.New("type already set to '%s'", sub.Type)
		}
		sub.Type = TypeFunction
		sub.Inputs = inputs
		sub.Outputs = outputs
		return nil
	}
}

// Web declares the subscription as a raw HTTP web handler endpoint.
func Web() Option {
	return func(sub *Subscription) error {
		if sub.Type != "" {
			return errors.New("type already set to '%s'", sub.Type)
		}
		sub.Type = TypeWeb
		return nil
	}
}

// InboundEvent declares the subscription as an inbound event sink.
// The inputs and outputs values are zero-value struct instances of the event's arguments and results. They do not appear
// in the OpenAPI document, which leaves out inbound events.
func InboundEvent(inputs any, outputs any) Option {
	return func(sub *Subscription) error {
		if sub.Type != "" {
			return errors.New("type already set to '%s'", sub.Type)
		}
		sub.Type = TypeInboundEvent
		sub.Inputs = inputs
		sub.Outputs = outputs
		return nil
	}
}

// Task declares the subscription as a workflow task endpoint.
// The inputs and outputs values are zero-value struct instances used for OpenAPI schema reflection.
func Task(inputs any, outputs any) Option {
	return func(sub *Subscription) error {
		if sub.Type != "" {
			return errors.New("type already set to '%s'", sub.Type)
		}
		sub.Type = TypeTask
		sub.Inputs = inputs
		sub.Outputs = outputs
		return nil
	}
}

// Workflow declares the subscription as a workflow graph endpoint.
// The inputs and outputs values are zero-value struct instances used for OpenAPI schema reflection.
func Workflow(inputs any, outputs any) Option {
	return func(sub *Subscription) error {
		if sub.Type != "" {
			return errors.New("type already set to '%s'", sub.Type)
		}
		sub.Type = TypeWorkflow
		sub.Inputs = inputs
		sub.Outputs = outputs
		return nil
	}
}

// Manual opts the subscription out of being activated and deactivated automatically when the microservice starts up and
// shuts down. It receives no requests until you call Connector.ActivateSubscription, typically once a resource that the
// handler depends on is ready. Call Connector.DeactivateSubscription before you release the resource, in OnShutdown at
// the latest.
func Manual() Option {
	return func(sub *Subscription) error {
		sub.Manual = true
		return nil
	}
}

// Automatic clears the [Manual] flag, restoring the default automatic activate/deactivate behavior.
func Automatic() Option {
	return func(sub *Subscription) error {
		sub.Manual = false
		return nil
	}
}

// Tag attaches one or more free-form labels to the subscription. Connector.Subscriptions returns the tags of each
// subscription, so that you can group related subscriptions for activation, deactivation, or other bulk operations.
// The framework does not parse tags. By convention, a tag is a short, lowercase identifier without hyphens or dots, such
// as "python", "billing" or "experimental". Tags of multiple calls accumulate, and duplicates are preserved as written.
// An empty tag is an error.
func Tag(tags ...string) Option {
	return func(sub *Subscription) error {
		for _, t := range tags {
			if t == "" {
				return errors.New("empty tag")
			}
		}
		sub.Tags = append(sub.Tags, tags...)
		return nil
	}
}

// Untag removes one or more tags previously attached with [Tag]. Tags not currently set are
// silently ignored. Provided for symmetry with [Tag] in programmatically composed option lists.
func Untag(tags ...string) Option {
	return func(sub *Subscription) error {
		if len(sub.Tags) == 0 || len(tags) == 0 {
			return nil
		}
		remove := make(map[string]bool, len(tags))
		for _, t := range tags {
			remove[t] = true
		}
		kept := sub.Tags[:0]
		for _, t := range sub.Tags {
			if !remove[t] {
				kept = append(kept, t)
			}
		}
		sub.Tags = kept
		return nil
	}
}

// NoTrace suppresses OpenTelemetry span creation for this subscription.
// Requests handled by this subscription will not appear in distributed traces.
// Useful for high-frequency or internal subscriptions that would otherwise add noise to traces.
func NoTrace() Option {
	return func(sub *Subscription) error {
		sub.NoTrace = true
		return nil
	}
}

// Trace clears the [NoTrace] flag, restoring the default behavior where each handled request creates an OpenTelemetry server span.
func Trace() Option {
	return func(sub *Subscription) error {
		sub.NoTrace = false
		return nil
	}
}
