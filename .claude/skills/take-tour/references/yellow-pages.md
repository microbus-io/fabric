# Yellow Pages

The `yellowpages.example` microservice demonstrates a SQL-backed microservice built on the sequel package. It persists `Person` records with fields for first name, last name, email, and birthday, and exposes the same create, load, store, delete and list operations twice: as JSON endpoints for other microservices and as REST endpoints on `/persons`, with a web UI for trying the REST API. If a SQL database is not configured, it falls back to a local SQLite file.

Explain the microservice to the user and present the following links for them to experiment with in their browser:

- http://localhost:8080/yellowpages.example/demo?method=POST&path=/persons&body=%7B%22firstName%22:%22Harry%22,%22lastName%22:%22Potter%22,%22email%22:%22hp@hogwarts.edu%22,%22birthday%22:%221980-07-31T00:00:00Z%22%7D - opens the web UI pre-filled to create a person record (push submit)
- http://localhost:8080/yellowpages.example/demo?method=GET&path=/persons - opens the web UI pre-filled to list all persons (push submit)
- http://localhost:8080/yellowpages.example/demo?method=DELETE&path=/persons/{personKey} - opens the web UI pre-filled to delete a person by key (replace {personKey} with the actual key, then push submit)

**Explore more** (offer, optional): prepare and show an overview of the microservice's features; the user may ask to see the full implementation code of any feature (show the full code, not just signatures).

Return to the Example Menu.
