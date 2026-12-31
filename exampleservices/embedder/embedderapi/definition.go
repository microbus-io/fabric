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

package embedderapi

import (
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "embedder.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "Embedder"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 7

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `Embedder computes sentence embeddings and the similarity of texts, with a sentence-transformers model that runs in a local Python subprocess.`

// MaxWorkers is the most calls to Python that each replica of the microservice runs at the same time. Other calls wait
// for their turn. A change takes effect when the microservice restarts.
var MaxWorkers = define.Config{ // MARKER: MaxWorkers
	Name:       "MaxWorkers",
	Value:      int(0),
	Default:    "2",
	Validation: "int [1,]",
}

// Embed returns the sentence embedding of a text, a vector that represents its meaning. Use it to search or group texts
// by meaning. To compare two texts, use Similarity instead. Embed is available once Python is initialized on the demo
// page.
var Embed = define.Function{ // MARKER: Embed
	Name: "Embed",
	Host: Hostname, Method: "GET", Route: ":443/embed",
	Manual: true, Tags: []string{"python"},
	In: EmbedIn{}, Out: EmbedOut{},
}

// EmbedIn are the input arguments of Embed.
type EmbedIn struct { // MARKER: Embed
	Text string `json:"text,omitzero" jsonschema_description:"Text is the input string to embed"`
}

// EmbedOut are the output arguments of Embed.
type EmbedOut struct { // MARKER: Embed
	Vector []float64 `json:"vector" jsonschema_description:"Vector is the embedding produced by the model"`
}

// Similarity returns how close two texts are in meaning, as the cosine similarity of their embeddings. A higher score
// means that they are closer. Similarity is available once Python is initialized on the demo page.
var Similarity = define.Function{ // MARKER: Similarity
	Name: "Similarity",
	Host: Hostname, Method: "GET", Route: ":443/similarity",
	Manual: true, Tags: []string{"python"},
	In: SimilarityIn{}, Out: SimilarityOut{},
}

// SimilarityIn are the input arguments of Similarity.
type SimilarityIn struct { // MARKER: Similarity
	A string `json:"a,omitzero" jsonschema_description:"A is the first input string"`
	B string `json:"b,omitzero" jsonschema_description:"B is the second input string"`
}

// SimilarityOut are the output arguments of Similarity.
type SimilarityOut struct { // MARKER: Similarity
	Score float64 `json:"score" jsonschema_description:"Score is the cosine similarity in [-1.0, 1.0]"`
}

// Demo serves a web page on which to initialize Python and try out Embed and Similarity.
var Demo = define.Web{ // MARKER: Demo
	Name: "Demo",
	Host: Hostname, Method: "ANY", Route: ":443/demo",
}

// DemoInit starts Python in the background and responds with the status, without waiting for Python to be ready. If
// Python is starting or ready already, DemoInit only responds with the status. Call it again to retry a start that
// failed.
var DemoInit = define.Web{ // MARKER: DemoInit
	Name: "DemoInit",
	Host: Hostname, Method: "POST", Route: ":443/demo/init",
}

// DemoStatus reports the status of Python and its latest output, as a long poll. Send the ETag of the last response in
// the If-None-Match header, and DemoStatus waits for a change before it responds. If nothing changes, it responds with
// a 204 shortly before the request times out, and the client can ask again. Without the header, it responds at once.
var DemoStatus = define.Web{ // MARKER: DemoStatus
	Name: "DemoStatus",
	Host: Hostname, Method: "GET", Route: ":443/demo/status",
}
