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

package hello

import (
	"bytes"
	"context"
	"html"
	"net/http"
	"strconv"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/control/controlapi"
	"github.com/microbus-io/fabric/frame"

	"github.com/microbus-io/fabric/exampleservices/calculator/calculatorapi"
	"github.com/microbus-io/fabric/exampleservices/hello/helloapi"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ helloapi.Client
)

/*
Service implements the hello.example microservice.

Hello is an example that shows many of the features of a microservice in one place, such as configs, web endpoints, a
ticker, and a call to another microservice.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	if svc.Deployment() != connector.LOCAL && svc.Deployment() != connector.TESTING {
		return errors.New("this example runs only in LOCAL deployment", "deployment", svc.Deployment())
	}
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

/*
Hello prints a greeting to the name in the name query argument, or to the World if there is none.
*/
func (svc *Service) Hello(w http.ResponseWriter, r *http.Request) error { // MARKER: Hello
	// If a name is provided, add a personal touch
	name := r.URL.Query().Get("name")
	if name == "" {
		name = "World"
	}

	// Prepare the greeting
	greeting := svc.Greeting()
	hello := greeting + ", " + name + "!\n"
	hello = strings.Repeat(hello, svc.Repeat())

	// Print the greeting
	w.Header().Set("Content-Type", "text/plain")
	w.Write([]byte(hello))
	return nil
}

/*
Echo responds with the incoming request, in the wire format of HTTP.
*/
func (svc *Service) Echo(w http.ResponseWriter, r *http.Request) error { // MARKER: Echo
	// Prevent the http package from serializing Go-http-client/1.1 as the user-agent
	if len(r.Header.Values("User-Agent")) == 0 {
		r.Header.Set("User-Agent", "")
	}
	w.Header().Set("Content-Type", "text/plain")
	err := r.Write(w)
	return errors.Trace(err)
}

/*
Ping pings all microservices, and lists the ID and hostname of each instance that responds.
*/
func (svc *Service) Ping(w http.ResponseWriter, r *http.Request) error { // MARKER: Ping
	var buf bytes.Buffer
	// Every microservice serves the control API, also at the hostname "all"
	for res := range controlapi.NewMulticastClient(svc).ForHost("all").Ping(r.Context()) {
		_, err := res.Get()
		if err != nil {
			continue // List only the microservices that respond
		}
		// The frame of the response identifies the microservice that sent it
		fromHost := frame.Of(res.HTTPResponse).FromHost()
		fromID := frame.Of(res.HTTPResponse).FromID()
		buf.WriteString(fromID)
		buf.WriteString(".")
		buf.WriteString(fromHost)
		buf.WriteString("\r\n")
	}

	w.Header().Set("Content-Type", "text/plain")
	w.Write(buf.Bytes())
	return nil
}

/*
Calculator serves a web page with a calculator. It leaves the calculation to the calculator microservice, to
demonstrate a call from one microservice to another.
*/
func (svc *Service) Calculator(w http.ResponseWriter, r *http.Request) error { // MARKER: Calculator
	var buf bytes.Buffer
	buf.WriteString(`<html><body><h1>Arithmetic Calculator</h1>`)
	buf.WriteString(`<form method=GET action="calculator"><table>`)

	err := r.ParseForm()
	if err != nil {
		return errors.Trace(err)
	}

	// X
	x := r.FormValue("x")
	buf.WriteString(`<tr><td>X</td><td><input name=x type=text value="`)
	buf.WriteString(html.EscapeString(x))
	buf.WriteString(`"></td></tr>`)

	// Op
	op := r.FormValue("op")
	buf.WriteString(`<tr><td>Op</td><td><select name=op>`)
	for _, o := range []string{"+", "-", "*", "/"} {
		buf.WriteString(`<option value="`)
		buf.WriteString(o)
		buf.WriteString(`"`)
		if o == op {
			buf.WriteString(` selected`)
		}
		buf.WriteString(`>`)
		buf.WriteString(o)
		buf.WriteString(`</option>`)
	}
	buf.WriteString(`</select></td></tr>`)

	// Y
	y := r.FormValue("y")
	buf.WriteString(`<tr><td>Y</td><td><input name=y type=text value="`)
	buf.WriteString(html.EscapeString(y))
	buf.WriteString(`"></td></tr>`)

	// Result
	buf.WriteString(`<tr><td>=</td><td id=result>`)
	if x != "" && y != "" && op != "" {
		xx, err := strconv.Atoi(x)
		if err != nil {
			return errors.New("x must be an integer", http.StatusBadRequest)
		}
		yy, err := strconv.Atoi(y)
		if err != nil {
			return errors.New("y must be an integer", http.StatusBadRequest)
		}
		// Call the calculator microservice using its client
		_, _, _, result, err := calculatorapi.NewClient(svc).Arithmetic(r.Context(), xx, op, yy)
		if err != nil {
			buf.WriteString(html.EscapeString(err.Error()))
		} else {
			buf.WriteString(strconv.Itoa(result))
		}
	}
	buf.WriteString(`</td></tr>`)

	buf.WriteString(`</table>`)
	buf.WriteString(`<input type=submit value="Calculate">`)
	buf.WriteString(`</form></body></html>`)

	w.Header().Set("Content-Type", "text/html")
	w.Write(buf.Bytes())
	return nil
}

/*
TickTock writes a message to the log every 10 seconds.
*/
func (svc *Service) TickTock(ctx context.Context) error { // MARKER: TickTock
	svc.LogInfo(ctx, "Ticktock")
	return nil
}

/*
BusPNG serves an image from the embedded resources.
*/
func (svc *Service) BusPNG(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: BusPNG
	return svc.ServeResFile("bus.png", w, r)
}

/*
Localization prints hello in the language that best matches the Accept-Language header of the request, or in English
if none does.
*/
func (svc *Service) Localization(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Localization
	hello, err := svc.LoadResString(r.Context(), "Hello")
	if err != nil {
		return errors.Trace(err)
	}
	w.Write([]byte(hello))
	return nil
}

/*
Root serves the home page of the application, at the root path of the HTTP ingress proxy.
*/
func (svc *Service) Root(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Root
	w.Write([]byte(`<html><body><h1>Microbus</h1></body></html>`))
	return nil
}
