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

package utils

// MaxHeaderBytes is the most bytes of headers that the HTTP ingress and egress take in one message from outside the
// application. It is half of what a message on the bus sets aside for headers, and the rest is for those that the bus
// adds.
const MaxHeaderBytes = 32 << 10
