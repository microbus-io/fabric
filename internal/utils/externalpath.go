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

import "strings"

// NormalizeExternalPath returns the path of an external URL, or a prefix of one, with the internal host that is its
// first segment written in one form: in lowercase, and without an empty port or the default port 443. For example,
// /My.Example:443/Path becomes /my.example/Path. The rest of the path is left as it is, and so is a path that does not start
// with a slash.
func NormalizeExternalPath(path string) string {
	if !strings.HasPrefix(path, "/") {
		return path
	}
	end := strings.IndexByte(path[1:], '/') + 1
	if end == 0 {
		end = len(path)
	}
	host := strings.ToLower(path[1:end])
	host = strings.TrimSuffix(host, ":443")
	host = strings.TrimSuffix(host, ":")
	return "/" + host + path[end:]
}
