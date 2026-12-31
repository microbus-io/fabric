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
Package mem provides pooled byte buffers, and tells how much memory the process may use.

The buffers reduce garbage-collector pressure on hot paths. They are drawn from a fixed set of power-of-two size classes,
from 1KB up to 4MB.

[Alloc] returns a pointer to an empty buffer with capacity for at least the requested size, drawn from the smallest
size class that fits; a request larger than the largest class is served by a plain allocation of that capacity. [Free]
takes the same pointer back and returns the buffer to its size class, but recycles only a buffer whose capacity
exactly matches a class: one larger than the largest class is left to the garbage collector.

Because a request is rounded up to the next class, a 4.1KB request occupies an 8KB buffer. The pool is therefore
intended for short-lived buffers that are allocated, used, and freed quickly, not for long-lived retention where the
rounding would waste memory for the whole hold. After Free, the buffer must not be read or written, as a later Alloc
may hand its bytes to another caller.

[Limit] returns the memory that the process may use. [BodiesLimit] sizes the memory that a proxy, such as the HTTP ingress,
has for the bodies that it relays. All functions are safe to call concurrently.
*/
package mem
