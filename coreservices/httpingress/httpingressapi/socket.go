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

package httpingressapi

import "time"

// Socket describes the WebSocket connection of a client, as it was when its replica of the HTTP ingress was asked.
type Socket struct {
	ID          string       `json:"id,omitzero" jsonschema_description:"Ingress-assigned connection ID"`
	Address     string       `json:"address,omitzero" jsonschema_description:"Address of the connection, which its client is told too, and which ForHost takes to call that client"`
	ConnectedAt time.Time    `json:"connectedAt,omitzero" jsonschema_description:"Time the connection opened"`
	Labels      SocketLabels `json:"labels,omitzero" jsonschema_description:"Labels that the application gave to the connection"`
	Draining    bool         `json:"draining,omitzero" jsonschema_description:"The client was asked to replace the connection, which takes calls until shortly after it did"`
}
