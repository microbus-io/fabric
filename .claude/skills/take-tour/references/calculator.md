# Calculator

The `calculator.example` microservice demonstrates basic functional endpoints (RPCs) that perform mathematical operations. It shows how to define typed request/response functions, handle input validation errors, and work with custom types like points.

Explain the microservice to the user and present the following links for them to experiment with in their browser:

- http://localhost:8080/calculator.example/arithmetic?x=5&op=*&y=8 - computes 5 * 8
- http://localhost:8080/calculator.example/square?x=5 - computes 5 squared
- http://localhost:8080/calculator.example/square?x=not-a-number - demonstrates input validation error handling
- http://localhost:8080/calculator.example/distance?p1.x=0&p1.y=0&p2.x=3&p2.y=4 - calculates distance between two points using a custom Point type

**Explore more** (offer, optional): prepare and show an overview of the microservice's features; the user may ask to see the full implementation code of any feature (show the full code, not just signatures).

Return to the Example Menu.
