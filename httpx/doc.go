/*
Copyright (c) 2023-2025 Microbus LLC and various contributors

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

/*
Package httpx includes HTTP utilities, some for microservices and others for the framework itself.

A microservice that works with HTTP directly, such as in a web handler, can use:
  - [MarshalPayload] and [UnmarshalPayload], which write and read JSON as microservices exchange it.
  - [Answerer], which sends more than one answer to a request.
  - [NewRequest] and [SetRequestBody], which take a body of any type, and [QArgs], which encodes query arguments.
  - [ResponseRecorder], which holds a response in memory, and [Copy], which writes a response to another writer.
  - [CertStore], which serves the TLS certificates of a listener.

Generated code uses [ReadInputPayload], [WriteInputPayload], [ReadOutputPayload] and [WriteOutputPayload]. The framework
uses the types and functions that fragment messages, that write them to the bus and read them back, and that match
routes. A microservice seldom needs these.
*/
package httpx
