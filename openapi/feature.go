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

package openapi

// The feature types are the values of the Type of an [Endpoint] and of the XFeatureType of an [Operation].
const (
	// FeatureFunction is a typed request/response endpoint (RPC).
	FeatureFunction = "function"
	// FeatureWeb is a raw HTTP handler endpoint.
	FeatureWeb = "web"
	// FeatureWorkflow is a workflow graph endpoint.
	FeatureWorkflow = "workflow"
	// FeatureTask is a workflow task endpoint.
	FeatureTask = "task"
	// FeatureOutboundEvent is an event that the microservice publishes. [Render] leaves outbound events out of the
	// document, so they are not available as LLM tools either.
	FeatureOutboundEvent = "outboundevent"
)
