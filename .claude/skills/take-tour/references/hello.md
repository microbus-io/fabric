# Hello

The `hello.example` microservice demonstrates a variety of framework capabilities including configuration properties, tickers, embedded static resources, and inter-service communication. It calls into `calculator.example` to show how microservices interact with each other, and multicasts a ping to discover all running microservices.

Explain the microservice to the user and present the following links for them to experiment with in their browser:

- http://localhost:8080/hello.example/echo - echoes back the raw HTTP request in wire format
- http://localhost:8080/hello.example/ping - multicasts a ping to discover all running microservices
- http://localhost:8080/hello.example/hello?name=Bella - greets the user using a configurable greeting
- http://localhost:8080/hello.example/calculator - renders a calculator UI that calls the calculator microservice
- http://localhost:8080/hello.example/bus.png - serves an embedded static image resource

**Explore more** (offer, optional): prepare and show an overview of the microservice's features; the user may ask to see the full implementation code of any feature (show the full code, not just signatures).

Return to the Example Menu.
