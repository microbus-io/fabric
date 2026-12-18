# OpenAPI Portal

The `openapi.core` portal aggregates the OpenAPI documents of every running service into a single interactive surface, so the user can take in the whole running app from the outside before drilling into any one microservice. A good first pick.

Explain the portal to the user and present the following links for them to experiment with in their browser:

- http://localhost:8080/openapi - Swagger-UI-style HTML browser; lists every running service and lets the user expand any one to see its endpoints, parameter tables, and sample payloads
- http://localhost:8080/openapi?hostname=calculator.example - the same browser scoped to a single service
- http://localhost:8080/openapi.json - the JSON aggregate document covering every running service, suitable for piping to other tools
- http://localhost:8080/openapi.json?hostname=calculator.example - the JSON document for a single service

Mention that the portal is generated automatically from each service's live subscriptions - there's no hand-maintained spec file to drift. The portal leaves out tasks, inbound events, and outbound events, so it shows only what's externally callable (functions, web handlers, workflow graphs).

**Explore more** (offer, optional): walk the user through the structure of one service's entry (tags, paths, parameters, request/response schemas) and how the JSON output would feed an LLM tool-calling client.

Return to the Example Menu.
