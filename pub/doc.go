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
Package pub provides the options that configure an outgoing request.

Pass the options to Connector.Request or Connector.Publish, or to the WithOptions method of a generated client:

	res, err := svc.Request(ctx,
		pub.GET("https://orders.example/orders/{id}"),
		pub.QueryArg("id", orderID),
		pub.Timeout(10*time.Second),
	)

A request starts out with the actor, the baggage, the client IP address and the Accept-Language header of the context
that it is made on. The options are then applied in order, and can replace any of these. If an option is in error, the
request is not sent, and the call that makes the request returns or yields the error.
*/
package pub
