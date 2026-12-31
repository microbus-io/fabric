/*
Copyright (c) 2023-2025 Microbus LLC and various contributors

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
Package middleware has the middleware with which the HTTP ingress processes requests on their way to a microservice and
responses on their way back, and the [Chain] that holds them. Use it to customize the default chain of the ingress, or as
building blocks of middleware of your own.
*/
package middleware

import (
	"strings"

	"github.com/microbus-io/fabric/connector"
)

// Middleware wraps the next handler of a chain in a handler that can process the request before it calls next, and the
// response after next returns. A handler that does not call next ends the chain, with the response that it writes or the
// error that it returns. The ingress sends the response only once the whole chain returned, so a handler can still change
// the headers after it calls next.
type Middleware func(next connector.HTTPHandler) connector.HTTPHandler

type link struct {
	name string
	mw   Middleware
}

// Chain is an ordered collection of named middleware, of which the first is the first to process a request.
// Middleware is located by its name, regardless of case, so give each middleware a unique name.
type Chain struct {
	links []link
}

// Append adds a middleware to the end of the chain.
func (ch *Chain) Append(name string, mw Middleware) {
	ch.links = append(ch.links, link{name: name, mw: mw})
}

// Prepend adds a middleware to the beginning of the chain.
func (ch *Chain) Prepend(name string, mw Middleware) {
	ch.links = append([]link{{name: name, mw: mw}}, ch.links...)
}

// InsertAfter inserts a middleware after the first occurrence of the named middleware, and reports whether it was found.
func (ch *Chain) InsertAfter(afterName string, name string, mw Middleware) (ok bool) {
	foundAt := ch.locate(afterName)
	if foundAt >= 0 {
		links := make([]link, 0, len(ch.links)+1)
		links = append(links, ch.links[:foundAt+1]...)
		links = append(links, link{name: name, mw: mw})
		links = append(links, ch.links[foundAt+1:]...)
		ch.links = links
	}
	return foundAt >= 0
}

// InsertBefore inserts a middleware before the first occurrence of the named middleware, and reports whether it was found.
func (ch *Chain) InsertBefore(beforeName string, name string, mw Middleware) (ok bool) {
	foundAt := ch.locate(beforeName)
	if foundAt >= 0 {
		links := make([]link, 0, len(ch.links)+1)
		links = append(links, ch.links[:foundAt]...)
		links = append(links, link{name: name, mw: mw})
		links = append(links, ch.links[foundAt:]...)
		ch.links = links
	}
	return foundAt >= 0
}

// Delete removes the first occurrence of the named middleware, and reports whether it was found.
func (ch *Chain) Delete(name string) (ok bool) {
	foundAt := ch.locate(name)
	if foundAt >= 0 {
		ch.links = append(ch.links[:foundAt], ch.links[foundAt+1:]...)
	}
	return foundAt >= 0
}

// Replace replaces the first occurrence of the named middleware, and reports whether it was found. The new middleware has
// the name that is given.
func (ch *Chain) Replace(name string, mw Middleware) (ok bool) {
	foundAt := ch.locate(name)
	if foundAt >= 0 {
		ch.links[foundAt] = link{name: name, mw: mw}
	}
	return foundAt >= 0
}

// Exists reports whether a middleware with the given name is in the chain.
func (ch *Chain) Exists(name string) (ok bool) {
	return ch.locate(name) >= 0
}

// locate finds the index of the first middleware with the given name.
func (ch *Chain) locate(name string) int {
	for i := range ch.links {
		if strings.EqualFold(ch.links[i].name, name) {
			return i
		}
	}
	return -1
}

// String returns the names of the middleware in the chain, in their order, separated by arrows.
func (ch *Chain) String() string {
	var sb strings.Builder
	for i := range ch.links {
		if i > 0 {
			sb.WriteString(" -> ")
		}
		sb.WriteString(ch.links[i].name)
	}
	return sb.String()
}

// Handlers returns the middleware of the chain, in their order.
func (ch *Chain) Handlers() (handlers []Middleware) {
	handlers = make([]Middleware, len(ch.links))
	for i := range ch.links {
		handlers[i] = ch.links[i].mw
	}
	return handlers
}

// Clear removes all middleware from the chain.
func (ch *Chain) Clear() {
	ch.links = nil
}
