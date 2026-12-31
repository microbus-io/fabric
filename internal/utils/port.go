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

package utils

const (
	// PrivatePort is the port of the endpoints that only the replicas of the same microservice may call.
	PrivatePort = "127"
	// TrustRootPort is the port of the trust roots, such as the token minters.
	TrustRootPort = "666"
)

// TrustOfPort returns the segment that a port has in the NATS subjects of requests: "private" for [PrivatePort], "danger"
// for [TrustRootPort], and "safe" for all others. The segment keeps a permission for any port from including the first two.
func TrustOfPort(port string) string {
	switch port {
	case PrivatePort:
		return "private"
	case TrustRootPort:
		return "danger"
	default:
		return "safe"
	}
}

// IsOrdinaryPort reports whether port 0, which stands for any port in a route, includes the port. It includes all but
// [PrivatePort] and [TrustRootPort].
func IsOrdinaryPort(port string) bool {
	return TrustOfPort(port) == "safe"
}
