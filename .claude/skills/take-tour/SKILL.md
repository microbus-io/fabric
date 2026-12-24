---
name: take-tour
description: Runs the guided tour of Microbus with its example microservices. Use only when the user asks to take the tour or to see the Microbus examples run.
license: Apache-2.0
metadata:
  author: microbus.io
---

**CRITICAL**: Do NOT explore or analyze other microservices unless explicitly instructed to do so. The instructions in this skill are self-contained to this microservice.

## Workflow

Copy this checklist and track your progress:

```
Take the agent-guided tour:
- [ ] Step 1: Download examples
- [ ] Step 2: Extend main app
- [ ] Step 3: Docker Compose
- [ ] Step 4: Run the example app
- [ ] Step 5: Example menu (OpenAPI portal + examples; loops until the user ends the tour)
- [ ] Step 6: Telemetry
- [ ] Step 7: Stop example app
- [ ] Step 8: Stop Docker containers
- [ ] Step 9: What's next
```

#### Step 1: Download Examples

Download the latest examples from Github.

```shell
git clone --depth 1 https://github.com/microbus-io/fabric temp-clone
rm -rf exampleservices
cp -r temp-clone/exampleservices .
rm -rf temp-clone  
```

The example files reference `github.com/microbus-io/fabric/exampleservices/...` internally. Replace all those references with the local module path.

#### Step 2: Extend Main App

Edit `main/main.go` and add the following block to the main `app` after the block of the core microservices.

```go
app.Add(
	// Example microservices
	helloworld.NewService(),
	hello.NewService(),
	messaging.NewService(),
	messaging.NewService(),
	messaging.NewService(),
	calculator.NewService(),
	eventsource.NewService(),
	eventsink.NewService(),
	yellowpages.NewService(),
	browser.NewService(),
	petstore.NewService(),
	login.NewService(),
	creditflow.NewService(),
	chatbox.NewService(),
	chatroom.NewService(),
	weather.NewService(),
	flightbooking.NewService(),
	// LLM core and providers - required by the chatbox, weather, and flight-booking demos
	llm.NewService(),
	claudellm.NewService(),
	chatgptllm.NewService(),
	geminillm.NewService(),
)
```

Add the appropriate imports too, again, replace all references to `github.com/microbus-io/fabric/exampleservices/...` with the local module path.

```go
import (
	"github.com/microbus-io/fabric/exampleservices/browser"
	"github.com/microbus-io/fabric/exampleservices/petstore"
	"github.com/microbus-io/fabric/exampleservices/calculator"
	"github.com/microbus-io/fabric/exampleservices/chatbox"
	"github.com/microbus-io/fabric/exampleservices/chatroom"
	"github.com/microbus-io/fabric/exampleservices/creditflow"
	"github.com/microbus-io/fabric/exampleservices/yellowpages"
	"github.com/microbus-io/fabric/exampleservices/eventsink"
	"github.com/microbus-io/fabric/exampleservices/eventsource"
	"github.com/microbus-io/fabric/exampleservices/flightbooking"
	"github.com/microbus-io/fabric/exampleservices/hello"
	"github.com/microbus-io/fabric/exampleservices/helloworld"
	"github.com/microbus-io/fabric/exampleservices/login"
	"github.com/microbus-io/fabric/exampleservices/messaging"
	"github.com/microbus-io/fabric/exampleservices/weather"
	"github.com/microbus-io/fabric/coreservices/httpingress/middleware"
	"github.com/microbus-io/fabric/coreservices/llm"
	"github.com/microbus-io/fabric/coreservices/claudellm"
	"github.com/microbus-io/fabric/coreservices/chatgptllm"
	"github.com/microbus-io/fabric/coreservices/geminillm"
)
```

Add the `LoginExample401Redirect` middleware to the HTTP ingress proxy using its `Init` method.

```go
httpingress.NewService().Init(func(svc *httpingress.Service) (err error) {
	svc.Middleware().Append("LoginExample401Redirect",
		middleware.OnRoute(
			func(path string) bool {
				return strings.HasPrefix(path, "/"+login.Hostname+"/")
			},
			middleware.ErrorPageRedirect(http.StatusUnauthorized, "/"+login.Hostname+"/login"),
		),
	)
	return nil
}),
```

Turn on WebSockets in the HTTP ingress proxy, for the chatroom. Add the following to `config.yaml`, or set the property if the file already configures `http.ingress.core`.

```yaml
http.ingress.core:
  WebSocketsEnabled: true
```

#### Step 3: Docker Compose

Ask the user if they'd like to install NATS and the LGTM stack using Docker Compose.

- [NATS](https://nats.io) is not required for the tour, but it is worthwhile learning
- The [Grafana LGTM](https://grafana.com/blog/2024/03/13/an-opentelemetry-backend-in-a-docker-image-introducing-grafana/otel-lgtm/) stack is also optional and only required for one step of the tour

If the answer is yes, do so using the following command.

```shell
docker compose -f setup/microbus.yaml -p microbus up -d
```

**CRITICAL**: Stop the Docker containers when the user ends the tour or exits the session.

```shell
docker compose -f setup/microbus.yaml -p microbus down
```

#### Step 4: Run the Example App

Change into the `main` directory and run the example app in the backgroun.

```shell
cd main
go run main.go
```

**CRITICAL**: Interrupt or kill the example app when the user ends the tour or exists the session.

#### Step 5: Example Menu

This is the hub of the tour. There are many things to explore and the user should drive, not click "next" a dozen times. Present the numbered menu below (keep the one-line descriptions) and let the user choose by number. If the user is unsure where to start, suggest 1 (the OpenAPI Portal) for a bird's-eye view of the whole running app before drilling into individual microservices.

When the user picks an item, read its file under `references/` in this skill's directory, present it, and offer the deeper "Explore more" dive if they want it. Do not read the files ahead of time. Then return here and present the menu again. Repeat until the user chooses "End the tour" (option 0), then proceed to Step 6.

```
1.  OpenAPI Portal - The whole running app from the outside: every service's endpoints in one interactive surface.
2.  Calculator     - Typed functional endpoints (RPCs), input validation, and custom types.
3.  Hello          - Config properties, tickers, embedded resources, and inter-service calls.
4.  Messaging      - Unicast, multicast, and direct addressing, plus the distributed cache.
5.  Browser        - Outbound HTTP requests through the egress proxy.
6.  Petstore       - A third-party REST API delegated one-for-one from its OpenAPI document.
7.  Yellow Pages   - A SQL-backed microservice with JSON and REST endpoints and a web UI.
8.  Login          - JWT authentication and role-based access control.
9.  Credit Flow    - Agentic workflows: fan-out/in, forEach, goto loops, subgraphs, reducers.
10. Chatbox        - LLM tool-calling, with a simulated provider and optional real providers.
11. Embedder       - A Go microservice using a real Python library for its compute.
12. Weather        - An LLM agent built as a durable workflow, chaining two tools to answer a question.
13. Flight Booking - An agentic workflow with a real human-in-the-loop pause (Interrupt/Resume) and a subgraph.
14. Chatroom       - Microservices that call the pages of browsers over WebSockets.
0.  End the tour.
```

| Item | File |
|---|---|
| 1 | `references/openapi-portal.md` |
| 2 | `references/calculator.md` |
| 3 | `references/hello.md` |
| 4 | `references/messaging.md` |
| 5 | `references/browser.md` |
| 6 | `references/petstore.md` |
| 7 | `references/yellow-pages.md` |
| 8 | `references/login.md` |
| 9 | `references/credit-flow.md` |
| 10 | `references/chatbox.md` |
| 11 | `references/embedder.md` |
| 12 | `references/weather.md` |
| 13 | `references/flight-booking.md` |
| 14 | `references/chatroom.md` |

#### Step 6: Telemetry

Reached when the user ends the tour from the Example Menu. Skip this step if the user elected not to install the LGTM stack with Docker.

Explain to the user that they can view the telemetry collected by Grafana at http://localhost:3000. Metrics and traces are visualized in [dashboards](http://localhost:3000/dashboards) and can also be viewed in the [metrics drill-down app](http://localhost:3000/a/grafana-metricsdrilldown-app) and the [traces drill-down app](http://localhost:3000/a/grafana-exploretraces-app).

Proceed to the next step.

#### Step 7: Stop Example App

Interrupt or kill the example app that was spun up earlier.

#### Step 8: Stop Docker Containers

Skip this step if the user elected not to install NATS and LGTM with Docker in step 3.

Stop the Docker containers that were started earlier.

```shell
docker compose -f setup/microbus.yaml -p microbus down
```

#### Step 9: What's Next

Tell the user this concludes the tour and suggest to them that they try creating their own microservice by prompting the agent. Offer a few example prompts to get them started:

1. "Create a microservice that converts between Fahrenheit and Celsius"
2. "Create a microservice that shortens URLs and redirects short links back to the original"
3. "Create a microservice that returns a random quote from a list stored in a resource file"
4. "Create a microservice that accepts a Markdown body and returns rendered HTML"
