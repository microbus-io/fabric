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

package loginapi

import (
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "login.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "Login"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 101

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The Login example signs users in with a bearer token, and shows pages that only users with certain roles can open.`

/*
Login renders a login form, and signs the user in when the form is submitted with valid credentials. It keeps the bearer
token of the user in a cookie, and redirects to the path in the src argument, or to Welcome if there is none or it leads
to another site. The known users are admin@example.com, manager@example.com and user@example.com, all with the password
"password".
*/
var Login = define.Web{ // MARKER: Login
	Name: "Login",
	Host: Hostname, Method: "ANY", Route: "/login",
}

// Logout clears the browser's bearer-token cookie and redirects to Login. Clearing the cookie does not revoke the token.
var Logout = define.Web{ // MARKER: Logout
	Name: "Logout",
	Host: Hostname, Method: "ANY", Route: "/logout",
}

/*
Welcome renders the page that the user sees after signing in, with the claims and the roles of the user. It requires any
of the three roles.
*/
var Welcome = define.Web{ // MARKER: Welcome
	Name: "Welcome",
	Host: Hostname, Method: "ANY", Route: "/welcome",
	RequiredClaims: "roles->'a' || roles->'m' || roles->'u'",
}

// AdminOnly renders a page that only admins can open.
var AdminOnly = define.Web{ // MARKER: AdminOnly
	Name: "AdminOnly",
	Host: Hostname, Method: "GET", Route: "/admin-only",
	RequiredClaims: "roles->'a'",
}

// ManagerOnly renders a page that only managers can open.
var ManagerOnly = define.Web{ // MARKER: ManagerOnly
	Name: "ManagerOnly",
	Host: Hostname, Method: "GET", Route: "/manager-only",
	RequiredClaims: "roles->'m'",
}
