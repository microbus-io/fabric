package weatherapi

import "github.com/microbus-io/fabric/define"

var _ = define.None

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "weather.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "Weather"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 10

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `Weather is an example of an LLM agent that answers questions about the weather. The LLM looks up the coordinates of a place, and then the forecast there.`

// LatLng returns the latitude and longitude of a place, given its name. Use it to find the coordinates that Forecast
// takes.
var LatLng = define.Function{ // MARKER: LatLng
	Name: "LatLng",
	Host: Hostname, Method: "ANY", Route: "/lat-lng",
	In: LatLngIn{}, Out: LatLngOut{},
}

// LatLngIn are the input arguments of LatLng.
type LatLngIn struct { // MARKER: LatLng
	Location string `json:"location,omitzero" jsonschema_description:"Location is a place name, e.g. San Francisco or London, UK"`
}

// LatLngOut are the output arguments of LatLng.
type LatLngOut struct { // MARKER: LatLng
	Lat float64 `json:"lat" jsonschema_description:"Lat is the latitude in decimal degrees"`
	Lng float64 `json:"lng" jsonschema_description:"Lng is the longitude in decimal degrees"`
}

// Forecast returns the weather forecast at a latitude and longitude. If you have only the name of the place, find its
// coordinates with LatLng first.
var Forecast = define.Function{ // MARKER: Forecast
	Name: "Forecast",
	Host: Hostname, Method: "ANY", Route: "/forecast",
	In: ForecastIn{}, Out: ForecastOut{},
}

// ForecastIn are the input arguments of Forecast.
type ForecastIn struct { // MARKER: Forecast
	Lat float64 `json:"lat,omitzero" jsonschema_description:"Lat is the latitude in decimal degrees"`
	Lng float64 `json:"lng,omitzero" jsonschema_description:"Lng is the longitude in decimal degrees"`
}

// ForecastOut are the output arguments of Forecast.
type ForecastOut struct { // MARKER: Forecast
	Summary             string  `json:"summary" jsonschema_description:"Summary is a short human-readable description of the conditions, e.g. Sunny with light winds"`
	TemperatureC        float64 `json:"temperatureC" jsonschema_description:"TemperatureC is the temperature in degrees Celsius"`
	PrecipitationChance int     `json:"precipitationChance" jsonschema_description:"PrecipitationChance is the chance of precipitation as a percentage from 0 to 100"`
}

// Answer is the task of the AskAgent workflow. It has an LLM answer the question, with LatLng and Forecast as its
// tools.
var Answer = define.Task{ // MARKER: Answer
	Name: "Answer",
	Host: Hostname, Method: "POST", Route: ":428/answer",
	In: AnswerIn{}, Out: AnswerOut{},
}

// AnswerIn are the input arguments of Answer.
type AnswerIn struct { // MARKER: Answer
	Question string `json:"question,omitzero"`
}

// AnswerOut are the output arguments of Answer.
type AnswerOut struct { // MARKER: Answer
	Answer string `json:"answer"`
}

// AskAgent answers a question about the weather, asked in natural language. It is a workflow in which an LLM finds the
// coordinates of the place with LatLng and the forecast there with Forecast, and then composes the answer.
var AskAgent = define.Workflow{ // MARKER: AskAgent
	Name: "AskAgent",
	Host: Hostname, Method: "GET", Route: ":428/ask-agent",
	In: AskAgentIn{}, Out: AskAgentOut{},
}

// AskAgentIn are the input arguments of AskAgent.
type AskAgentIn struct { // MARKER: AskAgent
	Question string `json:"question,omitzero" jsonschema_description:"Question is a natural-language weather question, e.g. What should I wear in Paris today?"`
}

// AskAgentOut are the output arguments of AskAgent.
type AskAgentOut struct { // MARKER: AskAgent
	Answer string `json:"answer" jsonschema_description:"Answer is the agent's natural-language reply"`
}

// Ask answers a question about the weather, asked in natural language. It runs the same agent as the AskAgent workflow
// in a single synchronous call, so you can try it from a browser. Use AskAgent for a run that has to survive a restart,
// or that can outlast a request.
var Ask = define.Function{ // MARKER: Ask
	Name: "Ask",
	Host: Hostname, Method: "ANY", Route: "/ask",
	In: AskIn{}, Out: AskOut{},
}

// AskIn are the input arguments of Ask.
type AskIn struct { // MARKER: Ask
	Q string `json:"q,omitzero" jsonschema_description:"Q is a natural-language weather question, e.g. What should I wear in Paris today?"`
}

// AskOut are the output arguments of Ask.
type AskOut struct { // MARKER: Ask
	Answer string `json:"answer" jsonschema_description:"Answer is the agent's natural-language reply"`
}
